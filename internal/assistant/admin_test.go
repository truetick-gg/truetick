package assistant

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"mchost/internal/store"
)

type roles map[string]string

func (r roles) GetUserByID(_ context.Context, id string) (store.User, error) {
	return store.User{ID: id, Role: r[id]}, nil
}

func TestAdminThreadsOnlyForPlatformAdmin(t *testing.T) {
	h := NewHandler(Deps{APIKey: "svc", Admins: roles{"a1": "admin", "s1": "staff"}, Threads: nil})
	for user, want := range map[string]int{"a1": http.StatusOK, "s1": http.StatusNotFound, "x": http.StatusNotFound} {
		if user == "a1" {
			h.d.Threads = emptyRepo{}
		}
		r := httptest.NewRequest(http.MethodGet, "/v1/admin/assistant/threads", nil)
		r.Header.Set("x-api-key", "svc")
		r.Header.Set("X-User-Id", user)
		rec := httptest.NewRecorder()
		h.adminThreads(rec, r)
		if rec.Code != want {
			t.Errorf("user %s: code %d, want %d", user, rec.Code, want)
		}
	}
}

type emptyRepo struct{}

func (emptyRepo) ListMessages(context.Context, string) ([]StoredMessage, error) { return nil, nil }
func (emptyRepo) AppendMessage(context.Context, StoredMessage) error            { return nil }
func (emptyRepo) AddUsage(context.Context, string, Usage, int64, int32) error   { return nil }
func (emptyRepo) MonthCost(context.Context, string) (int64, error)              { return 0, nil }
func (emptyRepo) LatestOpen(context.Context, string, string) (store.AssistantThread, bool, error) {
	return store.AssistantThread{}, false, nil
}
func (emptyRepo) Create(context.Context, store.AssistantThread) error     { return nil }
func (emptyRepo) Close(context.Context, string, string) error             { return nil }
func (emptyRepo) Delete(context.Context, string, string) error            { return nil }
func (emptyRepo) MonthConsumption(context.Context, string) (int64, error) { return 0, nil }
func (emptyRepo) MarkEscalated(context.Context, string) error             { return nil }
func (emptyRepo) SetSolved(context.Context, string, string, bool) error   { return nil }
func (emptyRepo) AdminList(context.Context, int32) ([]store.AssistantThreadRow, error) {
	return nil, nil
}
func (emptyRepo) Get(context.Context, string) (store.AssistantThread, bool, error) {
	return store.AssistantThread{}, false, nil
}
