// Package install runs the SETUP_ONLY pre-install pass for modpack servers:
// a throwaway itzg container downloads the pack into /data and exits, then the
// runnable container is created in its place. Wake-on-join stays fast because
// install manifests persist in the bind-mounted /data (ADR-0013, ADR-0017).
package install

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"sync"
	"time"

	"mchost/internal/lifecycle"
	"mchost/internal/provision"
	"mchost/internal/store"
)

// States is the state sink (satisfied by *registry.Cache + *store.Store glue).
type States interface {
	SetState(id string, s lifecycle.State)
	SetServerInstallError(ctx context.Context, id, msg string) error
}

// Specs builds container specs (satisfied by *provision.Provisioner).
type Specs interface {
	Spec(ctx context.Context, srv store.Server, port int, setupOnly bool) (lifecycle.ContainerSpec, error)
}

// Installer drives async modpack installs with a concurrency cap.
type Installer struct {
	eng     lifecycle.Engine
	specs   Specs
	st      States
	sem     chan struct{}
	timeout time.Duration
	active  sync.Map // id -> struct{}
	admit   func(store.Server) error
}

// SetAdmit wires the pre-install admission gate (M-3): a SETUP_ONLY install
// container consumes disk/CPU/RAM, so it must pass the same economic/disk checks
// as a wake (balance, email-verify, disk floor) — an unfunded/unverified account
// or a low-disk node must not run free installs. nil → no gate (default).
func (i *Installer) SetAdmit(fn func(store.Server) error) { i.admit = fn }

// New builds an Installer. maxConcurrent bounds parallel installs (disk/network
// protection); timeout bounds one install attempt end-to-end.
func New(eng lifecycle.Engine, specs Specs, st States, maxConcurrent int, timeout time.Duration) *Installer {
	if maxConcurrent < 1 {
		maxConcurrent = 1
	}
	return &Installer{eng: eng, specs: specs, st: st, sem: make(chan struct{}, maxConcurrent), timeout: timeout}
}

// Begin starts the install for srv in the background; duplicate Begins for a
// server with an install already in flight are ignored (exclusive per id).
// Returns true if the install was started.
func (i *Installer) Begin(srv store.Server) bool {
	if _, loaded := i.active.LoadOrStore(srv.ID, struct{}{}); loaded {
		return false // install already in flight
	}
	go i.run(srv)
	return true
}

// Active reports whether an install for id is in flight in this process.
// The reconciler uses it to distinguish a live install from one orphaned by
// a control-plane restart.
func (i *Installer) Active(id string) bool {
	_, ok := i.active.Load(id)
	return ok
}

func (i *Installer) run(srv store.Server) {
	defer i.active.Delete(srv.ID)

	// Admission gate (M-3) BEFORE consuming a concurrency slot or touching the
	// engine: deny installs for unfunded/unverified owners or a low-disk node so
	// they never spend pack-download disk/network/CPU for free.
	if i.admit != nil {
		if err := i.admit(srv); err != nil {
			i.fail(srv.ID, fmt.Sprintf("install admission denied: %v", err))
			return
		}
	}

	i.sem <- struct{}{}
	defer func() { <-i.sem }()

	ctx, cancel := context.WithTimeout(context.Background(), i.timeout)
	defer cancel()

	i.st.SetState(srv.ID, lifecycle.StateInstalling)
	// Drop the previous attempt's reason up front. On an agent node the
	// failure text travels as a one-shot RPC while the state rides every
	// heartbeat, so a lost report would otherwise show this attempt's
	// install_failed with the LAST attempt's reason. Cleared here, in the same
	// goroutine that later records the failure, a lost report degrades to an
	// empty reason rather than a wrong one.
	_ = i.st.SetServerInstallError(ctx, srv.ID, "")

	port, err := provision.HostPort(srv.Addr)
	if err != nil {
		i.fail(srv.ID, fmt.Sprintf("bad server addr: %v", err))
		return
	}

	// Idempotent from any prior state: drop whatever container exists
	// (/data persists), run the installer pass, then create the runnable one.
	_ = i.eng.Remove(ctx, srv.Container)

	setup, err := i.specs.Spec(ctx, srv, port, true)
	if err != nil {
		i.fail(srv.ID, fmt.Sprintf("build install spec: %v", err))
		return
	}
	if err := i.eng.Create(ctx, setup); err != nil {
		i.fail(srv.ID, fmt.Sprintf("create installer container: %v", err))
		return
	}
	if err := i.eng.Start(ctx, srv.Container); err != nil {
		i.fail(srv.ID, fmt.Sprintf("start installer container: %v", err))
		return
	}

	// After Start, the installer container must never outlive a failed install:
	// install_failed frees the capacity slot, so a still-running container would
	// silently over-commit the node. Removed on every path except success
	// (where the runnable container has replaced it).
	installerLive := true
	defer func() {
		if installerLive {
			_ = i.eng.Remove(context.Background(), srv.Container)
		}
	}()

	code, err := i.eng.Wait(ctx, srv.Container)
	if err != nil {
		var msg string
		if ctx.Err() != nil {
			logCtx, logCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer logCancel()
			tail, _ := i.eng.Logs(logCtx, srv.Container, 40)
			msg = fmt.Sprintf("install timed out after %s:\n%s", i.timeout, tail)
		} else {
			msg = fmt.Sprintf("wait for installer: %v", err)
		}
		i.fail(srv.ID, msg)
		return
	}
	if code != 0 {
		tail, _ := i.eng.Logs(ctx, srv.Container, 40)
		i.fail(srv.ID, fmt.Sprintf("installer exited with code %d:\n%s", code, tail))
		return
	}

	if err := i.eng.Remove(ctx, srv.Container); err != nil {
		i.fail(srv.ID, fmt.Sprintf("remove installer container: %v", err))
		return
	}
	installerLive = false // container already removed above; don't double-remove

	runnable, err := i.specs.Spec(ctx, srv, port, false)
	if err != nil {
		i.fail(srv.ID, fmt.Sprintf("build runnable spec: %v", err))
		return
	}
	if err := i.eng.Create(ctx, runnable); err != nil {
		i.fail(srv.ID, fmt.Sprintf("create runnable container: %v", err))
		return
	}

	_ = i.st.SetServerInstallError(context.Background(), srv.ID, "")
	i.st.SetState(srv.ID, lifecycle.StateHibernated)
	log.Printf("install: server %s: modpack %s/%s@%s installed", srv.ID, srv.ModpackPlatform, srv.ModpackRef, srv.ModpackVersion)
}

// ansiRe matches the terminal color sequences itzg/mc-image-helper put on
// every log line. The failure text is shown to the customer verbatim in the
// panel's <pre>, where they render as "[0;39m[39m" litter (atm-10, 2026-09-25).
var ansiRe = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)

func (i *Installer) fail(id, msg string) {
	msg = ansiRe.ReplaceAllString(msg, "")
	log.Printf("install: server %s: %s", id, msg)
	_ = i.st.SetServerInstallError(context.Background(), id, msg)
	i.st.SetState(id, lifecycle.StateInstallFailed)
}
