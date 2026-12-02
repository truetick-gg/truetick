package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"

	pb "mchost/internal/genpb/controlplane/v1"
	"mchost/internal/store"
)

// The REST body of POST /v1/servers/{id}:set-properties as the panel, the SDK
// and the MCP server send it, decoded by grpc-gateway itself: this mux has no
// marshaler option, like the ones cmd/controlplane builds. idleTimeoutMinutes
// is optional since the 2026-09-23 review of B08 (I3). A number is written, 0
// included — the panel always sends one (setServerPropertiesAction in
// web/app/actions.ts); a body without it, or with null, keeps the stored
// timeout, which is what an SDK or MCP call that leaves it out asks for.
func TestSetPropertiesRESTBodyIdleTimeout(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       int
	}{
		{"a number is written", `{"properties":{"difficulty":"hard"},"idleTimeoutMinutes":45}`, 45},
		{"0 is written: the node's global default", `{"properties":{"difficulty":"hard"},"idleTimeoutMinutes":0}`, 0},
		{"left out keeps the stored timeout", `{"properties":{"difficulty":"hard"}}`, 30},
		{"null keeps the stored timeout", `{"properties":{"difficulty":"hard"},"idleTimeoutMinutes":null}`, 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fc := newFakeCache()
			fc.m["s1"] = store.Server{ID: "s1", AccountID: "acct", State: "hibernated",
				Properties: map[string]string{"pvp": "false"}, IdleTimeoutMinutes: 30}
			mux := runtime.NewServeMux()
			if err := pb.RegisterControlPlaneHandlerServer(context.Background(), mux, playersSvc(fc, &fakeRouter{})); err != nil {
				t.Fatal(err)
			}

			req := httptest.NewRequest(http.MethodPost, "/v1/servers/s1:set-properties", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Grpc-Metadata-X-Account-Id", "acct")
			req.Header.Set("Grpc-Metadata-X-Actor-Kind", actorKindAccount)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
			}
			got := fc.m["s1"]
			if got.IdleTimeoutMinutes != tc.want {
				t.Fatalf("stored idle timeout = %d, want %d", got.IdleTimeoutMinutes, tc.want)
			}
			if got.Properties["difficulty"] != "hard" || got.Properties["pvp"] != "false" {
				t.Fatalf("properties = %v, want difficulty=hard applied and pvp=false kept", got.Properties)
			}
		})
	}
}

// Out of range is still refused over REST, and refused before anything is
// written.
func TestSetPropertiesRESTBodyRefusesAnIdleTimeoutOutOfRange(t *testing.T) {
	for _, body := range []string{
		`{"properties":{"difficulty":"hard"},"idleTimeoutMinutes":1441}`,
		`{"properties":{"difficulty":"hard"},"idleTimeoutMinutes":-1}`,
	} {
		fc := newFakeCache()
		fc.m["s1"] = store.Server{ID: "s1", AccountID: "acct", State: "hibernated",
			Properties: map[string]string{"pvp": "false"}, IdleTimeoutMinutes: 30}
		mux := runtime.NewServeMux()
		if err := pb.RegisterControlPlaneHandlerServer(context.Background(), mux, playersSvc(fc, &fakeRouter{})); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/servers/s1:set-properties", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Grpc-Metadata-X-Account-Id", "acct")
		req.Header.Set("Grpc-Metadata-X-Actor-Kind", actorKindAccount)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400", body, rec.Code)
		}
		if got := fc.m["s1"]; got.IdleTimeoutMinutes != 30 || len(got.Properties) != 1 {
			t.Fatalf("%s: a refused call changed the row to %v idle %d", body, got.Properties, got.IdleTimeoutMinutes)
		}
	}
}
