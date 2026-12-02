package payments

import (
	"encoding/json"
	"fmt"
	"strconv"
)

// Event is the subset of a Paddle Billing notification the top-up / clawback
// flow needs.
type Event struct {
	ID         string
	Type       string
	Status     string
	TotalCents int64
	Currency   string
	AccountID  string
	// Action is the adjustment action ("refund"/"chargeback"/"chargeback_reverse"/…)
	// on adjustment.* events; empty on transactions.
	Action string
	// ObjectID is data.id — the id of the entity the notification is ABOUT
	// (adj_… for adjustments, txn_… for transactions), as opposed to ID, which
	// identifies the delivery. One adjustment is announced twice (created, then
	// updated when Paddle approves it) with two different delivery ids but the
	// same ObjectID, so this is what refund idempotency must key on.
	ObjectID string
}

// ParseEvent extracts the fields from a Paddle Billing webhook body.
//
// Field paths verified against developer.paddle.com on 2026-08-27 (the previous
// note here said they were unverified guesses):
//   - transactions carry the amount at data.details.totals.total
//   - adjustments carry it at the top-level data.totals.total, with the action
//     at data.action and the state at data.status
//   - data.id is the entity id: `^adj_[a-z\d]{26}$` for adjustments
//   - data.totals.total is "Total after tax" and is POSITIVE; only `earnings`
//     goes negative (on tax adjustments), and we do not read that field
func ParseEvent(rawBody []byte) (Event, error) {
	var p struct {
		EventID   string `json:"event_id"`
		EventType string `json:"event_type"`
		Data      struct {
			ID           string `json:"id"`
			Status       string `json:"status"`
			CurrencyCode string `json:"currency_code"`
			Action       string `json:"action"`
			Details      struct {
				Totals struct {
					Total string `json:"total"`
				} `json:"totals"`
			} `json:"details"`
			Totals struct {
				Total string `json:"total"`
			} `json:"totals"`
			CustomData struct {
				AccountID string `json:"account_id"`
			} `json:"custom_data"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rawBody, &p); err != nil {
		return Event{}, err
	}
	// Transactions: data.details.totals.total. Adjustments: data.totals.total.
	totalStr := p.Data.Details.Totals.Total
	if totalStr == "" {
		totalStr = p.Data.Totals.Total
	}
	// Only money events are required to carry a total. Paddle delivers plenty of
	// notifications that have none (subscription.*, transaction.created, …), and
	// treating those as parse failures answered 400 to perfectly normal traffic
	// — which also made "schema drift" indistinguishable from routine deliveries
	// once the drop paths started logging.
	var cents int64
	if totalStr != "" {
		var err error
		cents, err = strconv.ParseInt(totalStr, 10, 64)
		if err != nil {
			return Event{}, fmt.Errorf("invalid total %q: %w", totalStr, err)
		}
	} else if isMoneyEventType(p.EventType) {
		return Event{}, fmt.Errorf("money event %s carries no total", p.EventType)
	}
	return Event{
		ID: p.EventID, Type: p.EventType, Status: p.Data.Status,
		TotalCents: cents, Currency: p.Data.CurrencyCode,
		AccountID: p.Data.CustomData.AccountID, Action: p.Data.Action,
		ObjectID: p.Data.ID,
	}, nil
}
