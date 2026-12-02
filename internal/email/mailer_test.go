package email

import (
	"bytes"
	"strings"
	"testing"
)

func TestBuildMessageStripsHeaderInjection(t *testing.T) {
	// An attacker-controlled "to" carrying CRLF must not smuggle a Bcc HEADER.
	// After stripping, "Bcc:" survives only as inert text glued into the To
	// value — never as its own header line — so injection is neutralized.
	msg := string(buildMessage("from@x.com", "victim@x.com\r\nBcc: evil@x.com", "", "Sub\r\nX-Inject: 1", "body", ""))
	head, _, _ := strings.Cut(msg, "\r\n\r\n")
	for _, line := range strings.Split(head, "\r\n") {
		if strings.HasPrefix(line, "Bcc:") || strings.HasPrefix(line, "X-Inject:") {
			t.Fatalf("header injection not stripped — line %q in:\n%s", line, msg)
		}
	}
	// Exactly the five intended headers, no injected line.
	if n := strings.Count(head, "\r\n"); n != 4 { // 5 lines => 4 separators
		t.Fatalf("header line count = %d, want 4 (5 headers):\n%q", n, head)
	}
}

func TestBuildMessage(t *testing.T) {
	from := "sender@example.com"
	to := "recipient@example.com"
	subject := "Test Subject"
	body := "This is the test body.\nWith multiple lines."

	msg := buildMessage(from, to, "", subject, body, "")
	msgStr := string(msg)

	// Check that required headers are present
	if !strings.Contains(msgStr, "From: "+from) {
		t.Errorf("message missing From header; got:\n%s", msgStr)
	}
	if !strings.Contains(msgStr, "To: "+to) {
		t.Errorf("message missing To header; got:\n%s", msgStr)
	}
	if !strings.Contains(msgStr, "Subject: "+subject) {
		t.Errorf("message missing Subject header; got:\n%s", msgStr)
	}
	if !strings.Contains(msgStr, "MIME-Version: 1.0") {
		t.Errorf("message missing MIME-Version header; got:\n%s", msgStr)
	}
	if !strings.Contains(msgStr, "Content-Type: text/plain; charset=UTF-8") {
		t.Errorf("message missing Content-Type header; got:\n%s", msgStr)
	}

	// Check that body is present
	if !strings.Contains(msgStr, body) {
		t.Errorf("message missing body; got:\n%s", msgStr)
	}

	// Check that line endings are CRLF (\r\n)
	if !bytes.Contains(msg, []byte("\r\n")) {
		t.Errorf("message missing CRLF line endings; got:\n%s", msgStr)
	}

	// Verify the structure: headers should end with double CRLF before body
	parts := strings.Split(msgStr, "\r\n\r\n")
	if len(parts) < 2 {
		t.Errorf("message should have header/body separator (double CRLF); got:\n%s", msgStr)
	}
}

func TestBuildMessageEdgeCases(t *testing.T) {
	tests := []struct {
		name    string
		from    string
		to      string
		subject string
		body    string
		checkFn func(t *testing.T, msg string)
	}{
		{
			name:    "empty body",
			from:    "a@b.com",
			to:      "c@d.com",
			subject: "Subject",
			body:    "",
			checkFn: func(t *testing.T, msg string) {
				if !strings.Contains(msg, "From: a@b.com") {
					t.Error("missing From")
				}
			},
		},
		{
			name:    "body with special characters",
			from:    "test@example.com",
			to:      "user@example.com",
			subject: "Verify Email",
			body:    "Click: https://example.com/verify?token=abc123!@#",
			checkFn: func(t *testing.T, msg string) {
				if !strings.Contains(msg, "abc123!@#") {
					t.Error("special characters not preserved in body")
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg := buildMessage(tt.from, tt.to, "", tt.subject, tt.body, "")
			msgStr := string(msg)
			tt.checkFn(t, msgStr)
		})
	}
}

// With an HTML body the message becomes multipart/alternative: plain part FIRST
// (clients pick the last part they support), both parts inside one boundary.
func TestBuildMessageMultipartAlternative(t *testing.T) {
	msg := string(buildMessage("a@b.com", "c@d.com", "", "Sub", "plain text body", "<html><body>hi</body></html>"))
	if !strings.Contains(msg, `Content-Type: multipart/alternative; boundary=`) {
		t.Fatalf("missing multipart content-type:\n%s", msg)
	}
	plainAt := strings.Index(msg, "Content-Type: text/plain")
	htmlAt := strings.Index(msg, "Content-Type: text/html")
	if plainAt < 0 || htmlAt < 0 || plainAt > htmlAt {
		t.Fatalf("want plain part before html part (plain=%d html=%d):\n%s", plainAt, htmlAt, msg)
	}
	if !strings.Contains(msg, "plain text body") || !strings.Contains(msg, "<html><body>hi</body></html>") {
		t.Fatalf("part bodies missing:\n%s", msg)
	}
	if !strings.HasSuffix(strings.TrimSpace(msg), "--") {
		t.Fatalf("missing closing boundary:\n%s", msg)
	}
	// Header-injection guard still applies on the multipart path.
	inj := string(buildMessage("a@b.com", "v@x.com\r\nBcc: evil@x.com", "", "S", "t", "<p>h</p>"))
	head, _, _ := strings.Cut(inj, "\r\n\r\n")
	for _, line := range strings.Split(head, "\r\n") {
		if strings.HasPrefix(line, "Bcc:") {
			t.Fatalf("header injection on multipart path: %q", line)
		}
	}
}

func TestVerifyEmailContent(t *testing.T) {
	link := "https://truetick.gg/verify?token=abc123"
	subject, text, html := VerifyEmailContent(link)
	if subject == "" || !strings.Contains(text, link) {
		t.Fatalf("plain part must carry the link: subject=%q text=%q", subject, text)
	}
	// Branded HTML: link as button href AND as paste-able fallback, brand grass
	// color, the 24h honesty note, and the didn't-sign-up disclaimer.
	if n := strings.Count(html, link); n < 2 {
		t.Fatalf("html must carry the link twice (button + fallback), got %d:\n%s", n, html)
	}
	for _, want := range []string{"#6cc24a", "24 hours", "Ignore this email", "TrueTick"} {
		if !strings.Contains(html, want) {
			t.Fatalf("html missing %q:\n%s", want, html)
		}
	}
}

func TestBuildMessageReplyTo(t *testing.T) {
	msg := string(buildMessage("from@tt.gg", "to@tt.gg", "user@example.com", "s", "body", ""))
	if !strings.Contains(msg, "Reply-To: user@example.com\r\n") {
		t.Fatalf("message lacks Reply-To header:\n%s", msg)
	}
}

func TestBuildMessageNoReplyToWhenEmpty(t *testing.T) {
	msg := string(buildMessage("from@tt.gg", "to@tt.gg", "", "s", "body", ""))
	if strings.Contains(msg, "Reply-To") {
		t.Fatalf("unexpected Reply-To header:\n%s", msg)
	}
}

func TestBuildMessageReplyToHeaderInjectionStripped(t *testing.T) {
	// hdrSafe strips CR/LF, so injected text cannot start a new header line —
	// the payload stays glued inside the single Reply-To value as inert text.
	msg := string(buildMessage("from@tt.gg", "to@tt.gg", "evil@x.io\r\nBcc: victim@y.io", "s", "body", ""))
	replyToLines := 0
	for _, line := range strings.Split(msg, "\r\n") {
		if strings.HasPrefix(line, "Bcc:") {
			t.Fatalf("header injection survived — line %q in:\n%s", line, msg)
		}
		if strings.HasPrefix(line, "Reply-To: ") {
			replyToLines++
		}
	}
	if replyToLines != 1 {
		t.Fatalf("want exactly one Reply-To line, got %d:\n%s", replyToLines, msg)
	}
}
