package payments

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"
)

const maxSkew = 5 * time.Minute

// VerifySignature validates a Paddle-Signature header ("ts=...;h1=...") against
// the raw request body: h1 == HMAC-SHA256(secret, ts + ":" + body), constant-time.
func VerifySignature(secret, sigHeader string, rawBody []byte, now time.Time) error {
	if secret == "" {
		return errors.New("signature secret must not be empty")
	}
	var ts, h1 string
	for _, part := range strings.Split(sigHeader, ";") {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			continue
		}
		switch kv[0] {
		case "ts":
			ts = kv[1]
		case "h1":
			h1 = kv[1]
		}
	}
	if ts == "" || h1 == "" {
		return errors.New("malformed Paddle-Signature header")
	}
	tsInt, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return errors.New("bad signature timestamp")
	}
	if d := now.Sub(time.Unix(tsInt, 0)); d > maxSkew || d < -maxSkew {
		return errors.New("signature timestamp out of range")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + ":"))
	mac.Write(rawBody)
	expected := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(expected), []byte(h1)) {
		return errors.New("signature mismatch")
	}
	return nil
}
