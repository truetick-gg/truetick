package sftp

import "testing"

func TestAuthenticator(t *testing.T) {
	hash, _ := HashPassword("good")
	lookup := func(id string) (bool, string, bool) {
		switch id {
		case "enabled":
			return true, hash, true
		case "disabled":
			return false, hash, true
		default:
			return false, "", false // unknown
		}
	}
	auth := NewAuthenticator(lookup)

	if !auth("enabled", "good") {
		t.Fatal("correct creds on enabled server must pass")
	}
	if auth("enabled", "bad") {
		t.Fatal("wrong password must fail")
	}
	if auth("disabled", "good") {
		t.Fatal("disabled server must fail even with the right password")
	}
	if auth("unknown", "good") {
		t.Fatal("unknown server must fail")
	}
}
