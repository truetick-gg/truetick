package limbo

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"

	"mchost/internal/protocol"
)

// Login-state plugin-message packet ids for Velocity's modern forwarding
// handshake, confirmed against a live capture (PrismarineJS/minecraft-data
// pc/1.21.11/protocol.json, cross-checked byte-for-byte against Velocity
// 4.0.0 traffic — spike journal 1c §96-105): login_plugin_request=0x04
// (clientbound in vanilla terms; here it's what our backend-role limbo
// SENDS to the proxy, mirroring how a real backend answers Velocity's own
// plugin-message convention) and login_plugin_response=0x02 (what the
// proxy answers with). NOT sourced from memory (hard rule 10) — read
// directly from mcdata and confirmed live.
const (
	loginPluginRequestID  = 0x04
	loginPluginResponseID = 0x02
)

// velocityForwardingChannel is Velocity's modern-forwarding plugin channel
// name, sent as the Login Plugin Request's payload channel string (spike
// journal 1c §71, §129).
const velocityForwardingChannel = "velocity:player_info"

// fwdIdentity is the player identity Velocity forwards through the modern
// forwarding handshake: the address Velocity saw the player connect from,
// the player's uuid/name, and the forwarding protocol version Velocity
// actually answered with (Velocity's findForwardingVersion picks this from
// what we request vs. what the connecting client's protocol supports —
// spike journal 1c §74-76, confirmed live at §156-168: a v1 request gets
// actualVersion=1, a v4 request gets actualVersion=4).
type fwdIdentity struct {
	Version int
	Addr    string
	Name    string
	UUID    [16]byte
}

// buildPluginRequest builds the body of a Login Plugin Request packet
// asking Velocity to forward modern player-info data:
// [varint msgID][string "velocity:player_info"][varint requestedVersion].
// msgID is echoed back by Velocity in its Login Plugin Response so the
// caller can match request to response; requestedVersion selects which
// forwarding version we ask for (spike journal 1c §71-76, §129-168 —
// format read from PlayerDataForwarding.java, confirmed live).
func buildPluginRequest(msgID int, requestedVersion int) []byte {
	var b bytes.Buffer
	_ = protocol.WriteVarInt(&b, msgID)
	_ = protocol.WriteString(&b, velocityForwardingChannel)
	_ = protocol.WriteVarInt(&b, requestedVersion)
	return b.Bytes()
}

// parseForwardingPayload decodes Velocity's modern-forwarding payload:
// [varint version][string addr][uuid 16B][string name][varint propsCount +
// props]. Format confirmed byte-for-byte against a live Velocity 4.0.0
// capture (spike journal 1c §129-146) and against Velocity's own
// PlayerDataForwarding.java source (§71-73).
//
// Each of the propsCount trailing properties is Velocity's signed
// player-texture property, written by ProtocolUtils.writeProperties as
// [string name][string value][bool signed][signed==true -> string
// signature]. fwdIdentity doesn't carry these (only version/addr/name/uuid
// matter for limbo's login), so every property is parsed field-by-field and
// discarded — parsed, not skipped-after-name and not read-to-EOF, so a
// corrupt payload still fails here instead of silently passing through with
// garbage identity fields. Our one live capture (spike journal 1c §135) has
// propsCount=0 because that spike harness ran with online-mode=false; that
// is a fact about the test rig, not about players in general — a premium
// player connecting through Velocity's default online-mode=true carries
// >=1 signed texture property, and that's the case this parser actually
// needs to accept in production.
func parseForwardingPayload(payload []byte) (fwdIdentity, error) {
	r := bytes.NewReader(payload)
	var id fwdIdentity

	version, _, err := protocol.ReadVarInt(r)
	if err != nil {
		return fwdIdentity{}, fmt.Errorf("forwarding payload: read version: %w", err)
	}
	id.Version = version

	addr, err := protocol.ReadString(r)
	if err != nil {
		return fwdIdentity{}, fmt.Errorf("forwarding payload: read addr: %w", err)
	}
	id.Addr = addr

	if _, err := io.ReadFull(r, id.UUID[:]); err != nil {
		return fwdIdentity{}, fmt.Errorf("forwarding payload: read uuid: %w", err)
	}

	name, err := protocol.ReadString(r)
	if err != nil {
		return fwdIdentity{}, fmt.Errorf("forwarding payload: read name: %w", err)
	}
	id.Name = name

	propsCount, _, err := protocol.ReadVarInt(r)
	if err != nil {
		return fwdIdentity{}, fmt.Errorf("forwarding payload: read propsCount: %w", err)
	}
	for i := 0; i < propsCount; i++ {
		if _, err := protocol.ReadString(r); err != nil {
			return fwdIdentity{}, fmt.Errorf("forwarding payload: read property[%d] name: %w", i, err)
		}
		if _, err := protocol.ReadString(r); err != nil {
			return fwdIdentity{}, fmt.Errorf("forwarding payload: read property[%d] value: %w", i, err)
		}
		signed, err := readBool(r)
		if err != nil {
			return fwdIdentity{}, fmt.Errorf("forwarding payload: read property[%d] signed: %w", i, err)
		}
		if signed {
			if _, err := protocol.ReadString(r); err != nil {
				return fwdIdentity{}, fmt.Errorf("forwarding payload: read property[%d] signature: %w", i, err)
			}
		}
	}

	return id, nil
}

// readBool reads Minecraft's 1-byte boolean wire format (0x00/0x01), the
// read-side counterpart to putBool (internal/limbo/play.go) which only
// writes.
func readBool(r io.Reader) (bool, error) {
	var b [1]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return false, err
	}
	return b[0] != 0, nil
}

// verifyAndParse verifies data's HMAC-SHA256 signature against secret, then
// parses the payload. data = [sig 32B][payload], sig =
// HMAC-SHA256(secret, payload) (Velocity's PlayerDataForwarding.java, spike
// journal 1c §71-73).
//
// This check is the ONLY barrier against a spoofed identity reaching limbo:
// spike journal 1c §170-192 confirmed live that Velocity itself never
// re-validates what a backend claims back in its Login Success — a backend
// that fails HMAC verification and continues anyway with garbage identity
// is accepted through to play regardless. hmac.Equal (constant-time) is
// used instead of bytes.Equal so this comparison doesn't leak timing
// information about how many signature bytes matched.
func verifyAndParse(secret, data []byte) (fwdIdentity, error) {
	const sigLen = sha256.Size // 32B
	if len(data) < sigLen {
		return fwdIdentity{}, errors.New("forwarding data shorter than hmac signature")
	}
	sig, payload := data[:sigLen], data[sigLen:]

	mac := hmac.New(sha256.New, secret)
	mac.Write(payload)
	want := mac.Sum(nil)
	if !hmac.Equal(sig, want) {
		return fwdIdentity{}, errors.New("forwarding hmac verification failed")
	}

	return parseForwardingPayload(payload)
}
