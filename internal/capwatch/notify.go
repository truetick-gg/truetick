package capwatch

import (
	"bytes"
	"encoding/json"
	"net/http"
	"time"
)

// NewNotifier ships one operator alert to Discord (webhook URL, env
// ALERT_DISCORD_WEBHOOK). Discord is the ONLY operator-alert channel by
// decision (ADR-0058): operator alerts used to fan out to email as well, over
// the same Resend account that carries customer mail (low balance, email
// verification, password reset) on a limited free plan — an alert only the
// founder reads was spending quota reserved for messages a paying customer
// needs. An empty webhook URL is a no-op: the alert still reaches the process
// log, which is where both call sites write it first (`capwatch ALERT:` /
// `memwatch ALERT:` in cmd/controlplane/main.go).
//
// Discord caps messages at 2000 chars, so the content is truncated below.
func NewNotifier(webhookURL string, client *http.Client, logf func(string, ...any)) func(subject, body string) {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	return func(subject, body string) {
		if webhookURL == "" {
			return
		}
		content := subject + "\n" + body
		if len(content) > 1900 {
			content = content[:1900] + "…"
		}
		payload, _ := json.Marshal(map[string]string{"content": content})
		resp, err := client.Post(webhookURL, "application/json", bytes.NewReader(payload))
		if err != nil {
			// err is a *url.Error embedding the full webhook URL, whose
			// path carries the Discord secret token — never log it verbatim.
			logf("capwatch: discord notify: transport error (URL redacted)")
			return
		}
		if resp.StatusCode >= 300 {
			logf("capwatch: discord notify: status %d", resp.StatusCode)
		}
		resp.Body.Close()
	}
}
