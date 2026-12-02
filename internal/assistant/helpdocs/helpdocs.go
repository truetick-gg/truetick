// Package helpdocs is the Help Center (web/content/help) embedded for the
// assistant's search_docs tool: platform claims get answered by quoting our own
// text, not from the model's memory.
package helpdocs

import (
	"embed"
	"regexp"
	"sort"
	"strings"
)

//go:embed content/*.md
var content embed.FS

type Hit struct {
	Slug, Title, URL, Section, Text string
}

type section struct {
	slug, title, heading, text string
}

var (
	titleRe = regexp.MustCompile(`(?m)^title:\s*"?(.*?)"?\s*$`)
	wordRe  = regexp.MustCompile(`[a-z0-9]+`)
	corpus  = load()
)

func load() []section {
	var out []section
	entries, _ := content.ReadDir("content")
	for _, e := range entries {
		raw, _ := content.ReadFile("content/" + e.Name())
		s := string(raw)
		slug := strings.TrimSuffix(e.Name(), ".md")
		title := slug
		if m := titleRe.FindStringSubmatch(s); m != nil {
			title = m[1]
		}
		if i := strings.Index(s[3:], "\n---"); strings.HasPrefix(s, "---") && i >= 0 {
			s = s[3+i+4:] // drop front matter
		}
		heading := ""
		var buf strings.Builder
		flush := func() {
			if t := strings.TrimSpace(buf.String()); t != "" {
				out = append(out, section{slug, title, heading, t})
			}
			buf.Reset()
		}
		for _, line := range strings.Split(s, "\n") {
			if strings.HasPrefix(line, "## ") {
				flush()
				heading = strings.TrimPrefix(line, "## ")
				continue
			}
			buf.WriteString(line + "\n")
		}
		flush()
	}
	return out
}

func words(s string) []string { return wordRe.FindAllString(strings.ToLower(s), -1) }

// stop: words every article is full of; matching them ranks by length, not topic.
var stop = map[string]bool{"the": true, "and": true, "why": true, "does": true, "what": true, "how": true, "server": true,
	"servers": true, "your": true, "my": true, "minecraft": true, "can": true, "not": true, "with": true, "this": true}

// same: exact, or a shared prefix of 5+ letters — so "hibernate" finds
// "hibernation" and "sleep" finds "sleeps" without a stemmer.
func same(q, w string) bool {
	if q == w {
		return true
	}
	n := 0
	for n < len(q) && n < len(w) && q[n] == w[n] {
		n++
	}
	return n >= 5
}

func hits(q []string, text string) int {
	c := 0
	for _, w := range words(text) {
		for _, x := range q {
			if same(x, w) {
				c++
				break
			}
		}
	}
	return c
}

// Search scores sections by query-word overlap (title and heading count
// double) and returns the best `limit`, each section's text capped at 2000
// bytes. Deliberately simple: 22 articles, and a score anyone can reason about.
func Search(query string, limit int) []Hit {
	var q []string
	for _, w := range words(query) {
		if len(w) > 2 && !stop[w] {
			q = append(q, w)
		}
	}
	if len(q) == 0 {
		return nil
	}
	type scored struct {
		s     section
		score int
	}
	var all []scored
	for _, s := range corpus {
		score := 2*hits(q, s.title+" "+s.heading) + hits(q, s.text)
		if score > 0 {
			all = append(all, scored{s, score})
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].score > all[j].score })
	if len(all) > limit {
		all = all[:limit]
	}
	out := make([]Hit, 0, len(all))
	for _, a := range all {
		text := a.s.text
		if len(text) > 2000 {
			text = text[:2000] + " […]"
		}
		out = append(out, Hit{Slug: a.s.slug, Title: a.s.title, URL: "https://truetick.gg/help/" + a.s.slug,
			Section: a.s.heading, Text: text})
	}
	return out
}
