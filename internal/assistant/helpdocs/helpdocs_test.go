package helpdocs

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The embedded copy must equal web/content/help byte for byte.
func TestEmbeddedCopyMatchesHelpCenter(t *testing.T) {
	src, err := filepath.Glob(filepath.Join("..", "..", "..", "web", "content", "help", "*.md"))
	if err != nil || len(src) == 0 {
		t.Fatalf("no help articles found (err=%v)", err)
	}
	for _, p := range src {
		want, _ := os.ReadFile(p)
		got, err := content.ReadFile("content/" + filepath.Base(p))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s drifted from the Help Center — run: bash scripts/sync-helpdocs.sh", filepath.Base(p))
		}
	}
	entries, _ := content.ReadDir("content")
	if len(entries) != len(src) {
		t.Fatalf("embedded %d articles, Help Center has %d — run: bash scripts/sync-helpdocs.sh", len(entries), len(src))
	}
}

func TestSearchFindsTheWakeArticleBySection(t *testing.T) {
	hits := Search("why does my server go to sleep hibernate", 3)
	if len(hits) == 0 || hits[0].Slug != "wake-hibernate" {
		t.Fatalf("hits = %+v, want wake-hibernate first", hits)
	}
	if !strings.HasPrefix(hits[0].URL, "https://truetick.gg/help/wake-hibernate") {
		t.Fatalf("url = %q", hits[0].URL)
	}
}

func TestSearchWithNoMatchReturnsNothing(t *testing.T) {
	if hits := Search("zzqqxx", 3); len(hits) != 0 {
		t.Fatalf("hits = %+v, want none", hits)
	}
}
