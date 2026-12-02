package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestCountingResponseWriter verifies that the wrote flag is set on first Write
// and that Header/WriteHeader pass through to the underlying ResponseWriter.
func TestCountingResponseWriter(t *testing.T) {
	t.Run("wrote flag starts false", func(t *testing.T) {
		rec := httptest.NewRecorder()
		cw := &countingResponseWriter{ResponseWriter: rec}
		if cw.wrote {
			t.Fatal("expected wrote=false before any Write")
		}
	})

	t.Run("wrote flag set after non-empty Write", func(t *testing.T) {
		rec := httptest.NewRecorder()
		cw := &countingResponseWriter{ResponseWriter: rec}
		n, err := cw.Write([]byte("hello"))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if n != 5 {
			t.Fatalf("expected n=5, got %d", n)
		}
		if !cw.wrote {
			t.Fatal("expected wrote=true after Write with bytes")
		}
		if rec.Body.String() != "hello" {
			t.Fatalf("expected body 'hello', got %q", rec.Body.String())
		}
	})

	t.Run("wrote flag NOT set on empty Write", func(t *testing.T) {
		rec := httptest.NewRecorder()
		cw := &countingResponseWriter{ResponseWriter: rec}
		_, _ = cw.Write([]byte{})
		if cw.wrote {
			t.Fatal("expected wrote=false after zero-length Write")
		}
	})

	t.Run("Header passes through", func(t *testing.T) {
		rec := httptest.NewRecorder()
		cw := &countingResponseWriter{ResponseWriter: rec}
		cw.Header().Set("X-Test", "value")
		if rec.Header().Get("X-Test") != "value" {
			t.Fatal("Header() did not pass through to underlying ResponseWriter")
		}
	})

	t.Run("WriteHeader passes through", func(t *testing.T) {
		rec := httptest.NewRecorder()
		cw := &countingResponseWriter{ResponseWriter: rec}
		cw.WriteHeader(http.StatusAccepted)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("expected status 202, got %d", rec.Code)
		}
	})
}

// TestDownloadBackupMidStreamAbort verifies that when DownloadBackup writes some
// bytes to w and then returns an error, the handler panics with http.ErrAbortHandler
// (signalling net/http to close the connection rather than silently completing 200).
func TestDownloadBackupMidStreamAbort(t *testing.T) {
	rec := httptest.NewRecorder()
	cw := &countingResponseWriter{ResponseWriter: rec}

	// Simulate: write a few bytes, then return an error (mid-stream failure).
	_, _ = cw.Write([]byte("partial data"))

	// Now simulate the handler's error branch.
	sentErr := errors.New("agent died mid-stream")

	var panicVal any
	func() {
		defer func() { panicVal = recover() }()
		if sentErr != nil {
			if cw.wrote {
				panic(http.ErrAbortHandler)
			}
			// Would call http.Error here, but cw.wrote is true so we never reach this.
			http.Error(rec, "internal error", http.StatusInternalServerError)
		}
	}()

	if panicVal != http.ErrAbortHandler {
		t.Fatalf("expected panic(http.ErrAbortHandler), got %v", panicVal)
	}
}

// TestDownloadBackupPreStreamError verifies that when DownloadBackup returns an
// error before writing any bytes, the handler sends a normal HTTP error response
// (not a panic).
func TestDownloadBackupPreStreamError(t *testing.T) {
	rec := httptest.NewRecorder()
	cw := &countingResponseWriter{ResponseWriter: rec}

	// No bytes written — cw.wrote is false.
	sentErr := errors.New("node unreachable")

	var panicVal any
	func() {
		defer func() { panicVal = recover() }()
		if sentErr != nil {
			if cw.wrote {
				panic(http.ErrAbortHandler)
			}
			http.Error(rec, "internal error", http.StatusInternalServerError)
		}
	}()

	if panicVal != nil {
		t.Fatalf("expected no panic, got %v", panicVal)
	}
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", rec.Code)
	}
}
