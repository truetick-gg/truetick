package assistant

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mchost/internal/store"
)

type escalatedRepo struct{ emptyRepo }

func (escalatedRepo) Get(context.Context, string) (store.AssistantThread, bool, error) {
	now := time.Now()
	return store.AssistantThread{ID: "t1", ServerID: "srv", AccountID: "acc", UserID: "u1", EscalatedAt: &now}, true, nil
}

// A turn holds the conversation: a support reply must not append into it
// (both write at max(seq)+1), so it is refused and nothing is written.
func TestAdminReplyWhileATurnRunsIsConflict(t *testing.T) {
	h := NewHandler(Deps{APIKey: "svc", Admins: roles{"a1": "admin"}, Threads: escalatedRepo{}})
	release, busy := h.reserve(Scope{ServerID: "srv", UserID: "u1"})
	if busy {
		t.Fatal("setup: conversation already reserved")
	}
	defer release()
	r := httptest.NewRequest(http.MethodPost, "/v1/admin/assistant/threads/t1/reply", strings.NewReader(`{"text":"hi"}`))
	r.SetPathValue("tid", "t1")
	r.Header.Set("x-api-key", "svc")
	r.Header.Set("X-User-Id", "a1")
	rec := httptest.NewRecorder()
	h.adminReply(rec, r)
	if rec.Code != http.StatusConflict {
		t.Fatalf("code = %d, want 409", rec.Code)
	}
}
