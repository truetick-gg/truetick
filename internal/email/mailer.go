package email

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"strings"
	"time"
)

// hdrSafe strips CR/LF so an attacker-controlled value (e.g. a signup email)
// can't inject extra SMTP headers (Bcc smuggling). Defense-in-depth: Signup
// also validates the address with net/mail before we ever reach here.
func hdrSafe(s string) string {
	return strings.NewReplacer("\r", "", "\n", "").Replace(s)
}

// Mailer sends transactional email. SMTPMailer is the prod impl; a nil Mailer
// means email is not configured (verification links aren't sent).
// htmlBody == "" sends a plain-text message; otherwise multipart/alternative
// with the plain part as the fallback.
type Mailer interface {
	Send(to, subject, textBody, htmlBody string) error
}

type SMTPMailer struct {
	addr string // host:port
	host string // the relay's name, for TLS and for PlainAuth's host check
	auth smtp.Auth
	from string

	// dialTimeout bounds the TCP connect, and ioTimeout the whole SMTP
	// conversation after it. smtp.SendMail had neither: a relay that accepted
	// the connection and then said nothing held the caller forever, and the
	// free-tier reap sweep sends its warnings from its own goroutine.
	dialTimeout time.Duration
	ioTimeout   time.Duration
}

// smtpDialTimeout and smtpIOTimeout are SMTPMailer's defaults: a connect
// that takes 15 seconds, or a one-message conversation still going after a
// minute, is a relay that is not going to deliver.
const (
	smtpDialTimeout = 15 * time.Second
	smtpIOTimeout   = time.Minute
)

func NewSMTPMailer(host string, port int, user, pass, from string) *SMTPMailer {
	return &SMTPMailer{
		addr:        fmt.Sprintf("%s:%d", host, port),
		host:        host,
		auth:        smtp.PlainAuth("", user, pass, host),
		from:        from,
		dialTimeout: smtpDialTimeout,
		ioTimeout:   smtpIOTimeout,
	}
}

// send delivers msg to one recipient: smtp.SendMail's conversation (EHLO,
// STARTTLS when the relay offers it, AUTH, MAIL, RCPT, DATA, QUIT), with a
// dial timeout and one deadline over everything after the connect. Unlike
// smtp.SendMail, a relay that only answers HELO is refused, not sent the
// message without authenticating.
func (m *SMTPMailer) send(to string, msg []byte) error {
	conn, err := net.DialTimeout("tcp", m.addr, m.dialTimeout)
	if err != nil {
		return err
	}
	if err := conn.SetDeadline(time.Now().Add(m.ioTimeout)); err != nil {
		conn.Close()
		return err
	}
	c, err := smtp.NewClient(conn, m.host) // reads the 220 greeting, under the deadline
	if err != nil {
		conn.Close()
		return err
	}
	defer c.Close()
	if err := c.Hello("localhost"); err != nil {
		return err
	}
	if ok, _ := c.Extension("STARTTLS"); ok {
		if err := c.StartTLS(&tls.Config{ServerName: m.host}); err != nil {
			return err
		}
	}
	if m.auth != nil {
		if ok, _ := c.Extension("AUTH"); !ok {
			return errors.New("smtp: server doesn't support AUTH")
		}
		if err := c.Auth(m.auth); err != nil {
			return err
		}
	}
	if err := c.Mail(m.from); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// altBoundary separates the multipart/alternative parts. Fixed (not random) is
// fine: both bodies are authored by us and never embed this marker.
const altBoundary = "=_truetick_alt_boundary"

// buildMessage constructs the raw SMTP message with proper headers and CRLF
// line endings. replyTo == "" omits the Reply-To header. htmlBody == ""
// produces plain text; otherwise a multipart/alternative with the plain part
// FIRST (clients render the last part they support, so HTML wins where
// available). Extracted as a pure function for testability (no network calls).
func buildMessage(from, to, replyTo, subject, textBody, htmlBody string) []byte {
	// Header values must not carry CR/LF (header-injection guard); the bodies
	// are after the blank line, so newlines there are fine.
	head := fmt.Sprintf("From: %s\r\nTo: %s\r\n", hdrSafe(from), hdrSafe(to))
	if replyTo != "" {
		head += "Reply-To: " + hdrSafe(replyTo) + "\r\n"
	}
	head += fmt.Sprintf("Subject: %s\r\nMIME-Version: 1.0\r\n", hdrSafe(subject))
	if htmlBody == "" {
		return []byte(head + "Content-Type: text/plain; charset=UTF-8\r\n\r\n" + textBody + "\r\n")
	}
	var b strings.Builder
	b.WriteString(head)
	b.WriteString("Content-Type: multipart/alternative; boundary=\"" + altBoundary + "\"\r\n\r\n")
	b.WriteString("--" + altBoundary + "\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n" + textBody + "\r\n")
	b.WriteString("--" + altBoundary + "\r\nContent-Type: text/html; charset=UTF-8\r\n\r\n" + htmlBody + "\r\n")
	b.WriteString("--" + altBoundary + "--\r\n")
	return []byte(b.String())
}

func (m *SMTPMailer) Send(to, subject, textBody, htmlBody string) error {
	msg := buildMessage(m.from, to, "", subject, textBody, htmlBody)
	return m.send(to, msg)
}

// SendReplyTo is Send with a Reply-To header — used by the support widget so
// the founder's reply lands in the visitor's inbox, not back at support@.
func (m *SMTPMailer) SendReplyTo(to, replyTo, subject, textBody, htmlBody string) error {
	msg := buildMessage(m.from, to, replyTo, subject, textBody, htmlBody)
	return m.send(to, msg)
}
