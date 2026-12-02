package main

import (
	"context"
	"log"
	"time"

	"mchost/internal/api"
	"mchost/internal/store"
)

// renameIntentLister is the store half of the boot restore (*store.Store).
type renameIntentLister interface {
	ListRenameIntents(ctx context.Context) ([]store.RenameIntent, error)
}

// renameIntentBootTimeout bounds the boot read of server_rename_intents.
const renameIntentBootTimeout = 30 * time.Second

// restoreRenameLatches is the first half of the held-rename restore (ADR-0083,
// Task 16b): it latches BOTH ids of every unsettled rename on the process-wide
// in-flight set. main runs it right after that set exists — before the local
// controller is built, before the first ReconcileAll, before any goroutine
// and before any listener — so nothing can reconcile, wake, move or create
// either id of a held pair before the settler has settled it
// (TestBootLatchesHeldRenamesBeforeAnythingCanReconcileOrWake pins the order).
// The intents it returns go to svc.RestoreHeldRenames once the service exists.
//
// An unreadable list is an error, and main refuses to start on it: starting
// with a held rename unlatched is the exact failure the intents exist to stop
// (the first reconcile or join would reprovision the old id into an empty
// world on a fresh port).
func restoreRenameLatches(ctx context.Context, st renameIntentLister, latch api.RenameLatch) ([]store.RenameIntent, error) {
	lctx, cancel := context.WithTimeout(ctx, renameIntentBootTimeout)
	defer cancel()
	intents, err := st.ListRenameIntents(lctx)
	if err != nil {
		return nil, err
	}
	api.LatchRenameIntents(latch, intents)
	log.Printf("rename intents at boot: %d held rename(s) latched", len(intents))
	return intents, nil
}
