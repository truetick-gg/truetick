// Package players manages Minecraft player-list json files (whitelist/ops/bans)
// and the helpers to mutate them. Pure logic only — no file or network I/O; the
// api layer performs reads/writes via the cluster router and Mojang resolution.
package players

import (
	"crypto/md5"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Source is the value written to the "source" field of ban/op entries.
const Source = "TrueTick"

// ExpiresForever is the expires value for permanent entries.
const ExpiresForever = "forever"

type WhitelistEntry struct {
	UUID string `json:"uuid"`
	Name string `json:"name"`
}

type OpEntry struct {
	UUID                string `json:"uuid"`
	Name                string `json:"name"`
	Level               int    `json:"level"`
	BypassesPlayerLimit bool   `json:"bypassesPlayerLimit"`
}

type BanEntry struct {
	UUID    string `json:"uuid"`
	Name    string `json:"name"`
	Created string `json:"created"`
	Source  string `json:"source"`
	Expires string `json:"expires"`
	Reason  string `json:"reason"`
}

type IpBanEntry struct {
	IP      string `json:"ip"`
	Created string `json:"created"`
	Source  string `json:"source"`
	Expires string `json:"expires"`
	Reason  string `json:"reason"`
}

var (
	ErrInvalidName   = errors.New("invalid Minecraft username")
	ErrInvalidIP     = errors.New("invalid IP address")
	ErrInvalidReason = errors.New("invalid reason")
)

var nameRe = regexp.MustCompile(`^[A-Za-z0-9_]{3,16}$`)

func ValidateName(name string) error {
	if !nameRe.MatchString(name) {
		return ErrInvalidName
	}
	return nil
}

func ValidateIP(ip string) (string, error) {
	ip = strings.TrimSpace(ip)
	// Strip leading zeros from each octet so "192.168.001.1" canonicalises to
	// "192.168.1.1"; net.ParseIP rejects leading-zero octets outright.
	if parts := strings.Split(ip, "."); len(parts) == 4 {
		for i, p := range parts {
			// Trim leading zeros but keep at least one digit.
			stripped := strings.TrimLeft(p, "0")
			if stripped == "" {
				stripped = "0"
			}
			parts[i] = stripped
		}
		ip = strings.Join(parts, ".")
	}
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return "", ErrInvalidIP
	}
	return parsed.String(), nil
}

func ValidateReason(r string) error {
	if len([]rune(r)) > 256 {
		return ErrInvalidReason
	}
	for _, c := range r {
		if c < 0x20 && c != '\t' {
			return ErrInvalidReason
		}
	}
	return nil
}

// OfflineUUID computes the deterministic offline-mode UUID for a username,
// matching java.util.UUID.nameUUIDFromBytes("OfflinePlayer:"+name)
// (RFC 4122 version-3, MD5-based).
func OfflineUUID(name string) string {
	h := md5.Sum([]byte("OfflinePlayer:" + name))
	h[6] = (h[6] & 0x0f) | 0x30 // version 3
	h[8] = (h[8] & 0x3f) | 0x80 // variant RFC 4122
	return fmt.Sprintf("%x-%x-%x-%x-%x", h[0:4], h[4:6], h[6:8], h[8:10], h[10:16])
}

func FormatTime(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04:05 -0700")
}

// Marshal serialises v as indented JSON with a trailing newline.
// A nil or empty slice marshals to "[]\n" rather than "null\n".
func Marshal(v any) ([]byte, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	// MarshalIndent of a nil slice yields "null"; force "[]".
	if strings.TrimSpace(string(b)) == "null" {
		b = []byte("[]")
	}
	return append(b, '\n'), nil
}

func parseJSON[T any](b []byte) ([]T, error) {
	if len(strings.TrimSpace(string(b))) == 0 {
		return nil, nil
	}
	var out []T
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func ParseWhitelist(b []byte) ([]WhitelistEntry, error) { return parseJSON[WhitelistEntry](b) }
func ParseOps(b []byte) ([]OpEntry, error)              { return parseJSON[OpEntry](b) }
func ParseBans(b []byte) ([]BanEntry, error)            { return parseJSON[BanEntry](b) }
func ParseIpBans(b []byte) ([]IpBanEntry, error)        { return parseJSON[IpBanEntry](b) }

// mcNameRe matches a bare Minecraft username.
var mcNameRe = regexp.MustCompile(`^[A-Za-z0-9_]{1,16}$`)

// plausibleName reports whether tok is a name we can act on (kick, ban).
//
// A server may truncate its own /list and mark the cut with a literal "..." —
// observed on prod, where a server running a fake-player plugin answered
// "There are 63 … bot14, ..." in 137 bytes total. Splitting on "," surfaced that
// marker as a player: the panel drew a non-existent player with a working Kick
// button and counted it toward "N online" (ADR-0048).
//
// One leading non-name character is tolerated: Bedrock players reach a Java server
// through Floodgate under a prefixed username (default "."), and they are real
// players the owner must still be able to kick.
func plausibleName(tok string) bool {
	if mcNameRe.MatchString(tok) {
		return true
	}
	r := []rune(tok)
	if len(r) < 2 {
		return false
	}
	return mcNameRe.MatchString(string(r[1:]))
}

// ParseOnline extracts player names from a Minecraft "/list" RCON response.
// Format: "There are N of a max of M players online: A, B, C".
// Tokens that are not plausible player names — such as a truncation marker the
// server appended — are dropped: the list must only name players that exist.
// The count the server claims is NOT the length of this list; see ParseOnlineCount.
func ParseOnline(out string) []string {
	idx := strings.LastIndex(out, ":")
	if idx < 0 {
		return nil
	}
	rest := strings.TrimSpace(out[idx+1:])
	if rest == "" {
		return nil
	}
	parts := strings.Split(rest, ",")
	names := make([]string, 0, len(parts))
	for _, p := range parts {
		if n := strings.TrimSpace(p); n != "" && plausibleName(n) {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return nil
	}
	return names
}

// ParseOnlineCount reads the count the server claims in its /list response
// ("There are N of a max of M players online: …"). It is the server's own claim
// about itself and may exceed len(ParseOnline(out)) when the server truncated the
// name list, so the panel must not derive "N online" from the names it received.
// ok=false when the response carries no count (then there is nothing honest to show).
func ParseOnlineCount(out string) (int, bool) {
	m := onlineCountRe.FindStringSubmatch(out)
	if len(m) < 2 {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, false
	}
	return n, true
}

// onlineCountRe pulls N out of "There are N of a max of M players online: …".
// Mirrors serverstats.listRe, which reads the same number for the metrics tile.
var onlineCountRe = regexp.MustCompile(`There are (\d+)`)
