package limbo

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"mchost/internal/protocol"
)

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("mustHex(%q): %v", s, err)
	}
	return b
}

// TestParseForwardingPayloadGolden pins parseForwardingPayload against a real
// live-captured Velocity 4.0.0 modern-forwarding payload (43B, spike journal
// 1c §135) — not a hand-built vector. The secret of the spike container that
// produced it is destroyed (journal §364), so this only exercises the
// payload decode, not the HMAC signature (see TestVerifyAndParseRoundTrip
// for that half, self-derived).
func TestParseForwardingPayloadGolden(t *testing.T) {
	payload := mustHex(t, "010a3137322e31372e302e3181a0139ace3a36d6ad15f942d998d5ea0d5370696b653163506c6179657200")
	id, err := parseForwardingPayload(payload)
	if err != nil {
		t.Fatal(err)
	}
	if id.Version != 1 || id.Addr != "172.17.0.1" || id.Name != "Spike1cPlayer" {
		t.Fatalf("identity = %+v", id)
	}
	wantUUID := mustHex(t, "81a0139ace3a36d6ad15f942d998d5ea")
	if !bytes.Equal(id.UUID[:], wantUUID) {
		t.Fatalf("uuid = %x, want %x", id.UUID, wantUUID)
	}
}

// TestVerifyAndParseRoundTrip covers the HMAC half golden can't: the spike
// container's real secret is gone (journal §364), so we sign the same real
// payload ourselves and check verifyAndParse accepts its own signature.
func TestVerifyAndParseRoundTrip(t *testing.T) {
	secret := []byte("test-secret-32-bytes-aaaaaaaaaaaa")
	payload := mustHex(t, "010a3137322e31372e302e3181a0139ace3a36d6ad15f942d998d5ea0d5370696b653163506c6179657200")
	mac := hmac.New(sha256.New, secret)
	mac.Write(payload)
	sig := mac.Sum(nil) // 32B
	id, err := verifyAndParse(secret, append(sig, payload...))
	if err != nil {
		t.Fatal(err)
	}
	if id.Name != "Spike1cPlayer" {
		t.Fatalf("identity = %+v", id)
	}
}

// TestVerifyAndParseWrongSecret pins the spike-journal §170-181 finding: our
// hmac.Equal check must honestly reject a signature made with a different
// secret, not panic and not fall through to parsing (Velocity itself never
// re-validates what a backend claims back — this check is the only barrier).
func TestVerifyAndParseWrongSecret(t *testing.T) {
	realSecret := []byte("real-secret-aaaaaaaaaaaaaaaaaaaa")
	wrongSecret := []byte("wrong-secret-bbbbbbbbbbbbbbbbbbb")
	payload := mustHex(t, "010a3137322e31372e302e3181a0139ace3a36d6ad15f942d998d5ea0d5370696b653163506c6179657200")
	mac := hmac.New(sha256.New, wrongSecret)
	mac.Write(payload)
	sig := mac.Sum(nil)

	if _, err := verifyAndParse(realSecret, append(sig, payload...)); err == nil {
		t.Fatal("expected error for signature made with the wrong secret")
	}
}

// TestVerifyAndParseTruncatedData pins that data shorter than the 32B
// signature errors cleanly instead of panicking on a slice out-of-range.
func TestVerifyAndParseTruncatedData(t *testing.T) {
	secret := []byte("test-secret-32-bytes-aaaaaaaaaaaa")
	short := mustHex(t, "aabbccdd") // far under 32B
	if _, err := verifyAndParse(secret, short); err == nil {
		t.Fatal("expected error for data shorter than hmac signature")
	}
}

// TestParseForwardingPayloadTruncated pins that a payload cut off mid-field
// (here: version + a partial address string, no uuid/name/propsCount at
// all) errors instead of panicking, matching the spike-journal §183 finding
// that our parser rejects garbage/short payloads cleanly.
func TestParseForwardingPayloadTruncated(t *testing.T) {
	var b bytes.Buffer
	_ = protocol.WriteVarInt(&b, 1)
	_ = protocol.WriteString(&b, "172.17.0.1")
	// no uuid, no name, no propsCount — payload ends here.
	if _, err := parseForwardingPayload(b.Bytes()); err == nil {
		t.Fatal("expected error for truncated payload")
	}
}

// TestParseForwardingPayloadAcceptsSignedProperty pins the review-1c-task-1
// fix: a real premium player connects through Velocity with its default
// online-mode=true and carries >=1 signed texture property (propsCount>0).
// The old code rejected this with an error, which would have refused every
// premium player on a public network — the golden capture's propsCount=0
// was an artifact of that spike's offline-mode test harness, not a general
// fact about players. parseForwardingPayload must parse (not blindly skip)
// each property field and discard the values, since fwdIdentity doesn't
// carry them.
func TestParseForwardingPayloadAcceptsSignedProperty(t *testing.T) {
	var b bytes.Buffer
	_ = protocol.WriteVarInt(&b, 1)
	_ = protocol.WriteString(&b, "172.17.0.1")
	b.Write(make([]byte, 16)) // uuid
	_ = protocol.WriteString(&b, "OnlinePlayer")
	_ = protocol.WriteVarInt(&b, 1) // propsCount=1
	_ = protocol.WriteString(&b, "textures")
	_ = protocol.WriteString(&b, "base64-value")
	putBool(&b, true) // signed=true -> signature field follows
	_ = protocol.WriteString(&b, "base64-signature")

	id, err := parseForwardingPayload(b.Bytes())
	if err != nil {
		t.Fatalf("parseForwardingPayload: %v", err)
	}
	if id.Name != "OnlinePlayer" {
		t.Fatalf("identity = %+v", id)
	}
}

// TestParseForwardingPayloadAcceptsMixedProperties covers propsCount=2 with
// one signed property (carries a trailing signature string) and one
// unsigned property (signed=false, no signature field) — the parser must
// track signed per-property, not assume every property in the array has
// the same shape.
func TestParseForwardingPayloadAcceptsMixedProperties(t *testing.T) {
	var b bytes.Buffer
	_ = protocol.WriteVarInt(&b, 1)
	_ = protocol.WriteString(&b, "172.17.0.1")
	b.Write(make([]byte, 16)) // uuid
	_ = protocol.WriteString(&b, "MixedPlayer")
	_ = protocol.WriteVarInt(&b, 2) // propsCount=2

	_ = protocol.WriteString(&b, "textures")
	_ = protocol.WriteString(&b, "base64-value")
	putBool(&b, true) // signed
	_ = protocol.WriteString(&b, "base64-signature")

	_ = protocol.WriteString(&b, "some-other-prop")
	_ = protocol.WriteString(&b, "value-2")
	putBool(&b, false) // unsigned -> no signature field

	id, err := parseForwardingPayload(b.Bytes())
	if err != nil {
		t.Fatalf("parseForwardingPayload: %v", err)
	}
	if id.Name != "MixedPlayer" {
		t.Fatalf("identity = %+v", id)
	}
}

// TestParseForwardingPayloadTruncatedMidProperty pins that a payload cut
// off partway through a property (name present, value/signed/signature
// missing) errors instead of panicking or silently succeeding — this is
// what distinguishes an honest parse-and-discard from "skip after name,
// ignore the rest," which would not notice this payload is malformed.
func TestParseForwardingPayloadTruncatedMidProperty(t *testing.T) {
	var b bytes.Buffer
	_ = protocol.WriteVarInt(&b, 1)
	_ = protocol.WriteString(&b, "172.17.0.1")
	b.Write(make([]byte, 16)) // uuid
	_ = protocol.WriteString(&b, "SomePlayer")
	_ = protocol.WriteVarInt(&b, 1) // propsCount=1
	_ = protocol.WriteString(&b, "textures")
	// cut off here: no value, no signed flag, no signature.

	if _, err := parseForwardingPayload(b.Bytes()); err == nil {
		t.Fatal("expected error for payload truncated mid-property")
	}
}

// TestBuildPluginRequest pins the Login Plugin Request body shape: [varint
// msgID][string "velocity:player_info"][varint requestedVersion]. Composed
// from the same protocol primitives buildPluginRequest itself must use, so
// this still catches field-order/content regressions (wrong channel string,
// swapped msgID/version) even though it shares primitives already covered
// by protocol's own tests.
func TestBuildPluginRequest(t *testing.T) {
	var want bytes.Buffer
	_ = protocol.WriteVarInt(&want, 7)
	_ = protocol.WriteString(&want, "velocity:player_info")
	_ = protocol.WriteVarInt(&want, 1)

	got := buildPluginRequest(7, 1)
	if !bytes.Equal(got, want.Bytes()) {
		t.Fatalf("buildPluginRequest(7, 1) = %x, want %x", got, want.Bytes())
	}

	// Round-trip decode as an extra check independent of the byte-equality
	// above: parse got back out with the same primitives and confirm the
	// fields, not just the raw bytes.
	r := bytes.NewReader(got)
	msgID, _, err := protocol.ReadVarInt(r)
	if err != nil || msgID != 7 {
		t.Fatalf("msgID = %d, err = %v", msgID, err)
	}
	channel, err := protocol.ReadString(r)
	if err != nil || channel != "velocity:player_info" {
		t.Fatalf("channel = %q, err = %v", channel, err)
	}
	version, _, err := protocol.ReadVarInt(r)
	if err != nil || version != 1 {
		t.Fatalf("version = %d, err = %v", version, err)
	}
	if r.Len() != 0 {
		t.Fatalf("trailing %d bytes after buildPluginRequest fields", r.Len())
	}
}
