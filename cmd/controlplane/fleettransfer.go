package main

import (
	"context"
	"fmt"
	"io"

	"mchost/internal/cluster"
)

// streamTransfer moves a server's data dir from its current (source) node to
// toNode: it snapshots the source (createBackup), then pipes the download from
// the source directly into an import on the target. It is decoupled from
// *cluster.Router (closures) so it is unit-testable without a live cluster.
//
// The source is addressed implicitly by serverID (the server is still assigned
// to the source until drain reassigns it AFTER a successful transfer); the
// target is addressed explicitly by toNode.
func streamTransfer(
	ctx context.Context,
	serverID, toNode string,
	createBackup func(ctx context.Context, serverID string) (backupID string, err error),
	download func(ctx context.Context, serverID, backupID string, w io.Writer) error,
	importToNode func(ctx context.Context, nodeID, serverID string, r io.Reader) error,
) error {
	backupID, err := createBackup(ctx, serverID)
	if err != nil {
		return fmt.Errorf("transfer: snapshot %s: %w", serverID, err)
	}
	pr, pw := io.Pipe()
	dlErrCh := make(chan error, 1)
	go func() {
		derr := download(ctx, serverID, backupID, pw)
		_ = pw.CloseWithError(derr) // nil -> clean EOF; err -> import sees it
		dlErrCh <- derr
	}()
	// Contract: importToNode must read pr to EOF or return an error. The
	// production caller (ImportServerDataToNode → localNode/remoteNode.
	// ImportServerData) always does (io.Copy/LimitReader, or a gRPC send error).
	// A caller that returned nil WITHOUT draining pr while the download goroutine
	// still had buffered bytes would hang both sides; that is why the unconditional
	// receive below is paired with pr.CloseWithError on the import-error path.
	importErr := importToNode(ctx, toNode, serverID, pr)
	if importErr != nil {
		_ = pr.CloseWithError(importErr) // unblock the download goroutine
	}
	dlErr := <-dlErrCh // always wait for the goroutine to finish
	if importErr != nil {
		return fmt.Errorf("transfer: import %s -> %s: %w", serverID, toNode, importErr)
	}
	if dlErr != nil {
		return fmt.Errorf("transfer: download %s: %w", serverID, dlErr)
	}
	return nil
}

// clusterTransferer is the production fleet.Transferer backed by *cluster.Router.
type clusterTransferer struct {
	router *cluster.Router
}

func (t clusterTransferer) Transfer(ctx context.Context, serverID, fromNode, toNode string) error {
	// fromNode is informational; CreateBackup/DownloadBackup route by serverID,
	// which still resolves to the source until drain reassigns after this returns.
	return streamTransfer(ctx, serverID, toNode,
		func(ctx context.Context, id string) (string, error) {
			meta, err := t.router.CreateBackup(ctx, id, "") // a drain's transport copy: no kind, no label
			return meta.ID, err
		},
		t.router.DownloadBackup,
		t.router.ImportServerDataToNode,
	)
}

// routerCapChecker is the production fleet.CapacityChecker: a node can host a
// RAM tier iff its total usable RAM is at least ramMb. This is a STATIC check —
// instantaneous oversell is separately enforced by wake-time admission, so drain
// only needs "could this tier ever run here", not "is there free RAM right now".
type routerCapChecker struct {
	router *cluster.Router
}

func (c routerCapChecker) CanHost(nodeID string, ramMb int) bool {
	snap, ok := c.router.CapacityForNode(nodeID)
	if !ok {
		return false
	}
	return snap.RAMUsableMB >= ramMb
}
