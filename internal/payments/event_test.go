package payments

import "testing"

const samplePayload = `{
  "event_id": "evt_123",
  "event_type": "transaction.completed",
  "data": {
    "status": "completed",
    "currency_code": "USD",
    "details": { "totals": { "total": "1000" } },
    "custom_data": { "account_id": "default" }
  }
}`

func TestParseEvent(t *testing.T) {
	ev, err := ParseEvent([]byte(samplePayload))
	if err != nil {
		t.Fatal(err)
	}
	if ev.ID != "evt_123" || ev.Type != "transaction.completed" || ev.Status != "completed" {
		t.Fatalf("meta: %+v", ev)
	}
	if ev.Currency != "USD" || ev.TotalCents != 1000 || ev.AccountID != "default" {
		t.Fatalf("fields: %+v", ev)
	}
	if _, err := ParseEvent([]byte("{not json")); err == nil {
		t.Fatal("expected error on bad json")
	}
}
