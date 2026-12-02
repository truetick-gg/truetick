package api

import "testing"

func TestNormalizeContribURL(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"lowercases host", "https://YouTube.com/watch", "youtube.com/watch"},
		{"strips www", "https://www.youtube.com/watch", "youtube.com/watch"},
		{"keeps identifying query, drops tracking", "https://youtube.com/watch?v=abc&utm_source=x", "youtube.com/watch?v=abc"},
		{"drops share token", "https://youtu.be/AbC?si=xyz", "youtu.be/AbC"},
		{"keeps distinct video ids distinct", "https://youtube.com/watch?v=AAAA", "youtube.com/watch?v=AAAA"},
		{"sorts remaining query", "https://a.test/x?b=2&a=1", "a.test/x?a=1&b=2"},
		{"drops fragment", "https://reddit.com/r/mc/post#comment", "reddit.com/r/mc/post"},
		{"drops trailing slash", "https://example.com/a/b/", "example.com/a/b"},
		{"collapses repeated slashes", "https://example.com/a//b", "example.com/a/b"},
		{"resolves dot segments", "https://example.com/a/../b", "example.com/b"},
		{"keeps path case", "https://youtu.be/AbC123", "youtu.be/AbC123"},
		{"scheme is not part of the key", "http://example.com/x", "example.com/x"},
		{"strips the scheme-default port", "https://example.com:443/x", "example.com/x"},
		{"keeps a non-default port", "https://example.com:8080/x", "example.com:8080/x"},
		{"bare root", "https://example.com/", "example.com"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := normalizeContribURL(c.in)
			if err != nil {
				t.Fatalf("normalizeContribURL(%q): %v", c.in, err)
			}
			if got != c.want {
				t.Fatalf("normalizeContribURL(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

// The dedup key gates money: a link that folds onto another link's key makes the
// second submitter a "duplicate", and a link that fails to fold pays twice for
// one piece of work. Both directions are asserted directly.
func TestNormalizeContribURLFoldsAndSeparates(t *testing.T) {
	same := [][2]string{
		{"http://example.com/x", "https://example.com/x"},
		{"https://www.youtube.com/watch?v=abc", "https://youtube.com/watch?v=abc&utm_campaign=q"},
		{"https://youtu.be/AbC", "https://youtu.be//AbC/"},
	}
	for _, p := range same {
		a, err := normalizeContribURL(p[0])
		if err != nil {
			t.Fatalf("normalizeContribURL(%q): %v", p[0], err)
		}
		b, err := normalizeContribURL(p[1])
		if err != nil {
			t.Fatalf("normalizeContribURL(%q): %v", p[1], err)
		}
		if a != b {
			t.Fatalf("%q and %q must share a key, got %q vs %q", p[0], p[1], a, b)
		}
	}
	// Different videos must NOT collide — this is the case that dropping the
	// whole query string broke: every youtube.com/watch link folded onto one key.
	x, err := normalizeContribURL("https://youtube.com/watch?v=AAAA")
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	y, err := normalizeContribURL("https://youtube.com/watch?v=BBBB")
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if x == y {
		t.Fatalf("distinct videos collapsed onto one key: %q", x)
	}
}

func TestNormalizeContribURLRejects(t *testing.T) {
	for _, in := range []string{"", "   ", "ftp://example.com/x", "javascript:alert(1)", "https://", "not a url"} {
		if got, err := normalizeContribURL(in); err == nil {
			t.Fatalf("normalizeContribURL(%q) = %q, want error", in, got)
		}
	}
}
