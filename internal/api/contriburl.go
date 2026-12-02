package api

import (
	"fmt"
	"net/url"
	"path"
	"sort"
	"strings"
)

// trackingParams name the CLICK, not the CONTENT. Everything not listed here is
// kept, because a canonical YouTube watch link identifies its video ONLY through
// ?v= — dropping the whole query would fold every watch URL on earth onto the
// single key "youtube.com/watch" and turn every submission after the first into
// a duplicate.
var trackingParams = map[string]bool{
	"fbclid": true, "gclid": true, "yclid": true, "msclkid": true,
	"mc_cid": true, "mc_eid": true, "igshid": true, "spm": true,
	"si": true, "ref": true, "ref_src": true, "feature": true,
}

func isTrackingParam(key string) bool {
	k := strings.ToLower(key)
	return strings.HasPrefix(k, "utm_") || trackingParams[k]
}

// normalizeContribURL folds a submitted link into the dedup key stored in
// contributions.url_norm, which carries a unique index: two accounts must not be
// able to claim the same video by decorating the link, and two different links
// must never land on one key.
//
// The key deliberately DROPS the scheme: http and https address the same page,
// and contributions.url keeps the original link verbatim for the reviewer to
// open, so the key has no reason to tell them apart. The host is lowercased,
// stripped of its scheme-default port and of every leading "www." label. The
// path is path.Clean'd, so "/x", "/./x", "/a/../x" and "//x" all fold together.
//
// Path CASE IS PRESERVED — YouTube and Modrinth ids are case-sensitive, so
// folding it would collide unrelated links.
func normalizeContribURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("empty url")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("parse url: %w", err)
	}
	switch u.Scheme {
	case "http", "https":
	default:
		return "", fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", fmt.Errorf("missing host")
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]" // IPv6 literal: re-bracket so the key stays parseable
	}
	if p := u.Port(); p != "" && !isDefaultPort(u.Scheme, p) {
		host += ":" + p
	}
	for strings.HasPrefix(host, "www.") {
		host = strings.TrimPrefix(host, "www.")
	}
	if host == "" {
		return "", fmt.Errorf("missing host")
	}
	cleaned := path.Clean("/" + strings.TrimPrefix(u.Path, "/"))
	if cleaned == "/" {
		cleaned = ""
	}
	out := host + cleaned
	if q := canonicalQuery(u.Query()); q != "" {
		out += "?" + q
	}
	return out, nil
}

func isDefaultPort(scheme, port string) bool {
	return (scheme == "http" && port == "80") || (scheme == "https" && port == "443")
}

// canonicalQuery drops tracking keys and re-encodes what is left. url.Values.Encode
// sorts by key, and the values under each key are sorted here, so ?a=1&b=2 and
// ?b=2&a=1 produce the same key.
func canonicalQuery(v url.Values) string {
	out := url.Values{}
	for k, vals := range v {
		if isTrackingParam(k) {
			continue
		}
		cp := append([]string(nil), vals...)
		sort.Strings(cp)
		out[k] = cp
	}
	return out.Encode()
}
