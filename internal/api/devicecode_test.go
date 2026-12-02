package api

import (
	"strings"
	"testing"
)

func TestGenUserCode(t *testing.T) {
	code, err := genUserCode()
	if err != nil {
		t.Fatalf("genUserCode error: %v", err)
	}

	// Must be exactly 9 chars: XXXX-XXXX
	if len(code) != 9 {
		t.Fatalf("len=%d, want 9 (XXXX-XXXX): %q", len(code), code)
	}
	if code[4] != '-' {
		t.Fatalf("no dash at position 4: %q", code)
	}

	// Characters before and after dash must all be from the safe alphabet.
	forbidden := "01ILO"
	half1 := code[:4]
	half2 := code[5:]
	for _, part := range []string{half1, half2} {
		for _, ch := range part {
			if strings.ContainsRune(forbidden, ch) {
				t.Fatalf("code %q contains look-alike char %q", code, ch)
			}
			if !strings.ContainsRune(userCodeAlphabet, ch) {
				t.Fatalf("code %q contains char %q not in alphabet", code, ch)
			}
		}
	}

	// Two calls must differ (extremely unlikely to collide with 31^8 space).
	code2, _ := genUserCode()
	if code == code2 {
		t.Fatalf("genUserCode returned identical codes: %q", code)
	}
}

func TestGenDeviceCode(t *testing.T) {
	dc, err := genDeviceCode()
	if err != nil {
		t.Fatalf("genDeviceCode error: %v", err)
	}

	if dc == "" {
		t.Fatal("genDeviceCode returned empty string")
	}

	// Must be URL-safe base64 (no +, /, or = padding characters).
	for _, ch := range dc {
		if ch == '+' || ch == '/' || ch == '=' {
			t.Fatalf("genDeviceCode returned non-URL-safe char %q in %q", ch, dc)
		}
	}

	// 32 random bytes → 43 base64url chars (RawURL, no padding).
	if len(dc) != 43 {
		t.Fatalf("len=%d, want 43: %q", len(dc), dc)
	}

	// Two calls must differ.
	dc2, _ := genDeviceCode()
	if dc == dc2 {
		t.Fatalf("genDeviceCode returned identical codes: %q", dc)
	}
}
