// Package obs holds lightweight observability wiring: Sentry error tracking and
// Healthchecks.io-style dead-man-switch pings (ADR-0030). Everything is
// config-gated and inert without env — the same "code wired, founder pastes the
// key later" pattern as the Paddle/SMTP/Umami rails.
package obs

import (
	"log"
	"net/http"
	"os"
	"time"

	"github.com/getsentry/sentry-go"
	sentryhttp "github.com/getsentry/sentry-go/http"
)

// enabled reports whether Sentry was successfully initialised. Package-global
// because the deferred Recover/Capture helpers are called from anywhere without
// a handle. Written once in Init before any goroutine reads it.
var enabled bool

// Init configures Sentry from SENTRY_DSN and returns a flush func to defer in
// main. An empty DSN (or a failed init) leaves error tracking disabled and
// returns a no-op flush — dev and key-less prod behave exactly as before.
//
// component sets ServerName (e.g. "controlplane" / "agent"); release tags the
// build (image tag / git sha) so issues group per deploy. TracesSampleRate is 0:
// errors only, which keeps us inside the free tier.
func Init(component, release string) func() {
	dsn := os.Getenv("SENTRY_DSN")
	if dsn == "" {
		log.Printf("obs: SENTRY_DSN unset — error tracking disabled")
		return func() {}
	}
	env := os.Getenv("SENTRY_ENVIRONMENT")
	if env == "" {
		env = "production"
	}
	if err := sentry.Init(sentry.ClientOptions{
		Dsn:              dsn,
		Environment:      env,
		Release:          release,
		ServerName:       component,
		TracesSampleRate: 0, // errors only — free-tier friendly
		BeforeSend: func(event *sentry.Event, hint *sentry.EventHint) *sentry.Event {
			// The backup-download handler panics with http.ErrAbortHandler on a
			// mid-stream failure by design (can't send an HTTP status after bytes
			// are on the wire). That's intentional flow control, not an error.
			if hint != nil && hint.RecoveredException == http.ErrAbortHandler {
				return nil
			}
			return event
		},
	}); err != nil {
		log.Printf("obs: sentry init failed (error tracking disabled): %v", err)
		return func() {}
	}
	enabled = true
	log.Printf("obs: sentry enabled (env=%s component=%s)", env, component)
	return func() { sentry.Flush(2 * time.Second) }
}

// Enabled reports whether Sentry is active.
func Enabled() bool { return enabled }

// Capture reports a non-fatal error to Sentry. No-op when disabled or err is nil.
func Capture(err error) {
	if !enabled || err == nil {
		return
	}
	sentry.CaptureException(err)
}

// Recover is deferred at the top of a background goroutine: it reports a panic to
// Sentry (tagged with label) and then RE-PANICS, preserving the existing
// semantics where an unrecovered goroutine panic crashes the process so Docker
// restarts it. A no-panic defer is a cheap no-op.
func Recover(label string) {
	r := recover()
	if r == nil {
		return
	}
	if enabled {
		hub := sentry.CurrentHub().Clone()
		hub.ConfigureScope(func(scope *sentry.Scope) {
			scope.SetTag("goroutine", label)
		})
		hub.Recover(r)
		sentry.Flush(2 * time.Second)
	}
	panic(r)
}

// HTTPMiddleware wraps an http.Handler so panics in HTTP handlers are reported
// to Sentry. When disabled it returns the handler unchanged (pass-through).
// Repanic is true so the existing net/http per-request recovery (and the
// intentional http.ErrAbortHandler abort on backup-download, dropped in
// BeforeSend) keep their behaviour.
func HTTPMiddleware(h http.Handler) http.Handler {
	if !enabled {
		return h
	}
	return sentryhttp.New(sentryhttp.Options{Repanic: true}).Handle(h)
}

// Pinger returns a best-effort dead-man-switch ping for a Healthchecks.io (or
// compatible) check URL: each call GETs the URL so a monitor that hasn't been
// pinged within its grace period fires an alert. An empty URL → no-op func.
//
// All errors are swallowed and the request is time-bounded: a down monitor must
// never break or stall the billing/quota/backup loop that pings it.
func Pinger(url string) func() {
	if url == "" {
		return func() {}
	}
	client := &http.Client{Timeout: 5 * time.Second}
	return func() {
		resp, err := client.Get(url)
		if err != nil {
			return
		}
		_ = resp.Body.Close()
	}
}
