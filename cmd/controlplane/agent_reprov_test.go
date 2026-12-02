package main

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"testing"

	"mchost/internal/clustersvc"
	clusterv1 "mchost/internal/genpb/cluster/v1"
	"mchost/internal/lifecycle"
	"mchost/internal/provision"
	"mchost/internal/store"
)

// Task 16b fix round 1, I2: an agent never reprovisions an id the control
// plane holds. After an agent restart its rename freeze is gone, the control
// plane's snapshot PUTs the held OLD id, mc_<old> is missing (the node step
// renamed it) and ContainerMissing → Reprovision would boot <old> into an
// empty world on a fresh port. The agent now asks AuthorizeWake first.

func reprovFixture(t *testing.T, ask func(context.Context, string) (*clusterv1.AuthorizeWakeResponse, error)) (agentReprovisioner, lifecycle.Engine) {
	t.Helper()
	as := clustersvc.NewAgentStore()
	as.Put(store.Server{ID: "maple", Container: "mc_maple", Addr: "127.0.0.1:25707", RamMB: 2048})
	as.SetAddr("maple", "127.0.0.1:25707")
	eng := lifecycle.NewFakeEngine()
	prov := provision.New(eng, provision.NewPortAllocator(25700, 25799), provision.Config{DataRoot: t.TempDir()}, nil)
	return agentReprovisioner{store: as, prov: prov, ask: ask}, eng
}

func verdict(ok bool, reason string) func(context.Context, string) (*clusterv1.AuthorizeWakeResponse, error) {
	return func(context.Context, string) (*clusterv1.AuthorizeWakeResponse, error) {
		return &clusterv1.AuthorizeWakeResponse{Ok: ok, Reason: reason}, nil
	}
}

func TestAgentReprovisionSkipsAnIDTheControlPlaneHolds(t *testing.T) {
	for name, ask := range map[string]func(context.Context, string) (*clusterv1.AuthorizeWakeResponse, error){
		"moving":  verdict(false, "moving"),
		"unknown": verdict(false, "unknown"),
		"rpc error": func(context.Context, string) (*clusterv1.AuthorizeWakeResponse, error) {
			return nil, errors.New("rpc error: code = Unavailable desc = connection refused")
		},
		"no control plane wired": nil,
	} {
		t.Run(name, func(t *testing.T) {
			r, eng := reprovFixture(t, ask)
			if err := r.Reprovision(context.Background(), "maple"); err == nil {
				t.Fatal("Reprovision went ahead — want it skipped (an error; the next tick retries)")
			}
			if st, _ := eng.Status(context.Background(), "mc_maple"); st != lifecycle.ContainerMissing {
				t.Fatalf("mc_maple = %v, want still missing — no container may be created", st)
			}
		})
	}
}

// Recreating a missing container is not a wake: an economic refusal (and a
// frozen account) does not stop it, and an authorized id is recreated too.
func TestAgentReprovisionProceedsOnAnyOtherVerdict(t *testing.T) {
	for _, reason := range []string{"", "balance", "email", "quota", "grant", "spend_cap", "frozen"} {
		t.Run("reason="+reason, func(t *testing.T) {
			var asked string
			r, eng := reprovFixture(t, func(_ context.Context, id string) (*clusterv1.AuthorizeWakeResponse, error) {
				asked = id
				return &clusterv1.AuthorizeWakeResponse{Ok: reason == "", Reason: reason}, nil
			})
			if err := r.Reprovision(context.Background(), "maple"); err != nil {
				t.Fatalf("Reprovision: %v", err)
			}
			if asked != "maple" {
				t.Fatalf("AuthorizeWake asked for %q, want maple", asked)
			}
			if st, _ := eng.Status(context.Background(), "mc_maple"); st == lifecycle.ContainerMissing {
				t.Fatal("mc_maple was not recreated")
			}
		})
	}
}

// The production agent must wire ask: without it the gate fails closed and the
// agent would never reprovision a missing container again. runAgent is not
// unit-testable, so this pins the wiring on agent.go's source.
func TestAgentWiresTheReprovisionGate(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "agent.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found, wired := 0, 0
	ast.Inspect(f, func(n ast.Node) bool {
		cl, ok := n.(*ast.CompositeLit)
		if !ok {
			return true
		}
		if id, ok := cl.Type.(*ast.Ident); !ok || id.Name != "agentReprovisioner" {
			return true
		}
		found++
		for _, e := range cl.Elts {
			if kv, ok := e.(*ast.KeyValueExpr); ok {
				if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "ask" {
					wired++
				}
			}
		}
		return true
	})
	if found == 0 || wired != found {
		t.Fatalf("agentReprovisioner literals in agent.go = %d, with ask wired = %d — every one must ask the control plane", found, wired)
	}
}
