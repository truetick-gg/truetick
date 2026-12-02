package api

import (
	"testing"

	pb "mchost/internal/genpb/controlplane/v1"
)

// Every registered RPC must be classified: either in the scope map (key-allowed
// with a scope) or in the explicit key-denied set. A new RPC added without
// classification fails this test — the forcing function for scope hygiene.
func TestEveryRPCClassified(t *testing.T) {
	for _, m := range pb.ControlPlane_ServiceDesc.Methods {
		full := "/controlplane.v1.ControlPlane/" + m.MethodName
		scope, keyAllowed := requiredScope(full)
		if _, ok := classified[full]; !ok {
			t.Errorf("%s is unclassified — add to scopeByMethod, keyDenied, or keyAnyScope", m.MethodName)
		}
		if keyAllowed && scope == "" && !keyAnyScope[full] {
			t.Errorf("%s: key-allowed with empty scope but not in keyAnyScope", m.MethodName)
		}
		if !keyAllowed && scope != "" {
			t.Errorf("%s: denied but has scope %q", m.MethodName, scope)
		}
	}
}

func TestRequiredScopeKnownMethods(t *testing.T) {
	if s, ok := requiredScope(pb.ControlPlane_ListServers_FullMethodName); !ok || s != "servers:read" {
		t.Fatalf("ListServers → %q,%v", s, ok)
	}
	if s, ok := requiredScope(pb.ControlPlane_CreateServer_FullMethodName); !ok || s != "servers:write" {
		t.Fatalf("CreateServer → %q,%v", s, ok)
	}
	// key-management is denied to keys (using literal string — Task 5 adds the const)
	if _, ok := requiredScope("/controlplane.v1.ControlPlane/CreateApiKey"); ok {
		t.Fatal("CreateApiKey must be denied to key callers")
	}
}

// TestNetworkRPCScopesPinned pins the exact classification of the five network
// RPCs. They flipped from keyDenied (1a: privacy not yet enforced) to public
// scopes when 1b shipped enforcement — a silent downgrade (e.g. DeleteNetwork
// to servers:read) must fail loudly, not pass the completeness-only checks.
func TestNetworkRPCScopesPinned(t *testing.T) {
	for _, m := range []string{"CreateNetwork", "DeleteNetwork", "AttachServer", "DetachServer"} {
		if s, ok := requiredScope("/controlplane.v1.ControlPlane/" + m); !ok || s != "servers:write" {
			t.Fatalf("%s → %q,%v; want servers:write", m, s, ok)
		}
	}
	if s, ok := requiredScope("/controlplane.v1.ControlPlane/ListNetworks"); !ok || s != "servers:read" {
		t.Fatalf("ListNetworks → %q,%v; want servers:read", s, ok)
	}
}

func TestPublicScope(t *testing.T) {
	// Key-accessible method → returns scope + true.
	if s, ok := PublicScope("/controlplane.v1.ControlPlane/CreateServer"); !ok || s != "servers:write" {
		t.Fatalf("CreateServer: got %q,%v; want servers:write,true", s, ok)
	}
	if s, ok := PublicScope("/controlplane.v1.ControlPlane/ListServers"); !ok || s != "servers:read" {
		t.Fatalf("ListServers: got %q,%v; want servers:read,true", s, ok)
	}
	// Explicitly denied admin method → ("", false).
	if s, ok := PublicScope("/controlplane.v1.ControlPlane/AdminGetStats"); ok || s != "" {
		t.Fatalf("AdminGetStats: got %q,%v; want \"\",false", s, ok)
	}
	// Auth method (keyDenied) → ("", false).
	if s, ok := PublicScope("/controlplane.v1.ControlPlane/Login"); ok || s != "" {
		t.Fatalf("Login: got %q,%v; want \"\",false", s, ok)
	}
	// Unmapped method → ("", false).
	if s, ok := PublicScope("/controlplane.v1.ControlPlane/DoesNotExist"); ok || s != "" {
		t.Fatalf("DoesNotExist: got %q,%v; want \"\",false", s, ok)
	}
	// keyAnyScope method (no specific scope) → ("", true).
	if s, ok := PublicScope("/controlplane.v1.ControlPlane/WhoAmI"); !ok || s != "" {
		t.Fatalf("WhoAmI: got %q,%v; want \"\",true", s, ok)
	}
}
