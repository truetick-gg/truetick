package email

import (
	"encoding/base64"
	"net"
	"net/textproto"
	"strings"
	"testing"
	"time"
)

// smtpSession is what fakeSMTP saw of one client conversation.
type smtpSession struct {
	lines []string // every command line the client sent
	data  string   // the message after DATA, dot-unstuffed
}

// fakeSMTP accepts one connection on 127.0.0.1 and speaks just enough SMTP
// for one message: a 220 greeting, EHLO advertising AUTH PLAIN (no STARTTLS),
// then AUTH, MAIL, RCPT, DATA and QUIT. It reports the session when the
// client quits or goes away.
func fakeSMTP(t *testing.T) (host string, port int, session <-chan smtpSession) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	out := make(chan smtpSession, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		tp := textproto.NewConn(conn)
		var s smtpSession
		defer func() { out <- s }()
		tp.PrintfLine("220 fake.local ESMTP")
		for {
			line, err := tp.ReadLine()
			if err != nil {
				return
			}
			s.lines = append(s.lines, line)
			switch strings.ToUpper(strings.SplitN(line, " ", 2)[0]) {
			case "EHLO":
				tp.PrintfLine("250-fake.local")
				tp.PrintfLine("250 AUTH PLAIN")
			case "AUTH":
				tp.PrintfLine("235 2.7.0 accepted")
			case "MAIL", "RCPT":
				tp.PrintfLine("250 2.1.0 ok")
			case "DATA":
				tp.PrintfLine("354 go ahead")
				b, err := tp.ReadDotBytes()
				if err != nil {
					return
				}
				s.data = string(b)
				tp.PrintfLine("250 2.0.0 queued")
			case "QUIT":
				tp.PrintfLine("221 2.0.0 bye")
				return
			default:
				tp.PrintfLine("502 5.5.1 unrecognized")
			}
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)
	return addr.IP.String(), addr.Port, out
}

// The conversation smtp.SendMail held, step for step: EHLO, AUTH PLAIN with
// the configured credentials (allowed without TLS only because the relay is
// on 127.0.0.1), MAIL FROM, RCPT TO, the message, QUIT.
func TestSMTPMailerSendsOneMessage(t *testing.T) {
	host, port, session := fakeSMTP(t)
	m := NewSMTPMailer(host, port, "user", "pass", "hello@truetick.gg")

	if err := m.Send("owner@x.com", "Subject line", "plain body", ""); err != nil {
		t.Fatalf("Send: %v", err)
	}

	var s smtpSession
	select {
	case s = <-session:
	case <-time.After(5 * time.Second):
		t.Fatal("the fake relay never saw the conversation end")
	}
	want := []string{
		"EHLO localhost",
		"AUTH PLAIN " + base64.StdEncoding.EncodeToString([]byte("\x00user\x00pass")),
		"MAIL FROM:<hello@truetick.gg>",
		"RCPT TO:<owner@x.com>",
		"DATA",
		"QUIT",
	}
	if got := strings.Join(s.lines, "\n"); got != strings.Join(want, "\n") {
		t.Fatalf("commands:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
	if !strings.Contains(s.data, "Subject: Subject line") || !strings.Contains(s.data, "plain body") {
		t.Fatalf("message the relay received:\n%s", s.data)
	}
}

// A relay that accepts the connection and never says a word must not hold
// the caller forever. The free-tier reap sweep sends its warnings from its
// own goroutine, and one hung relay would stall every later pass.
func TestSMTPMailerGivesUpOnARelayThatNeverAnswers(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	held := make(chan net.Conn, 8)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			held <- c // keep it open, say nothing
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		for {
			select {
			case c := <-held:
				c.Close()
			default:
				return
			}
		}
	})
	addr := ln.Addr().(*net.TCPAddr)
	m := NewSMTPMailer(addr.IP.String(), addr.Port, "user", "pass", "hello@truetick.gg")
	m.ioTimeout = 200 * time.Millisecond

	done := make(chan error, 1)
	go func() { done <- m.Send("owner@x.com", "Subject line", "plain body", "") }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Send reported success to a relay that never answered")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Send still blocked 5s into a 200ms deadline")
	}
}
