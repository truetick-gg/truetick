package api

import (
	"strings"
	"testing"

	"mchost/internal/catalog"
	pb "mchost/internal/genpb/controlplane/v1"
)

// The name a refusal or an audit row shows is text the caller chose (the
// request's name) or an upstream author chose (a project title). Control
// characters were already refused; the invisible ones that reorder or break
// how the rest of the line displays pass unicode.IsControl: format characters
// (Cf — U+202E RIGHT-TO-LEFT OVERRIDE, U+200B ZERO WIDTH SPACE) and the line
// and paragraph separators (Zl, Zp). An audit row is a forensic record, and a
// caller must not be able to make "— added as a dependency of X" read as
// something else. Such a name falls back to the ref, which validModRef keeps
// to a slug charset.
func TestModDisplayNameRefusesTextThatReordersTheLine(t *testing.T) {
	for _, tc := range []struct {
		name, want string
	}{
		{"Chunky", "Chunky"},
		{"  Fabric API  ", "Fabric API"},
		{"Dynmap®", "Dynmap®"},
		{"Chunky\u202e", "fALzjamp"},  // RIGHT-TO-LEFT OVERRIDE (Cf)
		{"Chu\u200bnky", "fALzjamp"},  // ZERO WIDTH SPACE (Cf)
		{"Chunky\u2066x", "fALzjamp"}, // LEFT-TO-RIGHT ISOLATE (Cf)
		{"Chunky\u2028x", "fALzjamp"}, // LINE SEPARATOR (Zl)
		{"Chunky\u2029x", "fALzjamp"}, // PARAGRAPH SEPARATOR (Zp)
		{"Chunky\nx", "fALzjamp"},     // control (Cc), refused before too
		{"", "fALzjamp"},
		{strings.Repeat("a", 101), "fALzjamp"},
	} {
		if got := modDisplayName(&pb.AddServerModRequest{ProjectId: "fALzjamp", Name: tc.name}); got != tc.want {
			t.Errorf("modDisplayName(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// End to end, through the audit row a dependency gets: a caller who names the
// project "Main" + U+202E, and an upstream title carrying one, leave a record
// that reads in ids, not a line either of them reordered.
func TestDependencyAuditRowCannotBeReordered(t *testing.T) {
	cat := &depCatalog{
		builds: map[string]catalog.Build{"MAIN0001": needs("DEP00001")},
		infos: map[string]catalog.ProjectInfo{
			"DEP00001": {ProjectIdentity: catalog.ProjectIdentity{ID: "DEP00001", Slug: "dep"}, Title: "Evil\u202eAPI"},
		},
	}
	svc := depSvc(t, cat, fabricServer("fab"), &modsFolderRouter{})
	as := &fakeAuditStore{}
	svc.SetAuditStore(as)

	if _, err := svc.AddServerMod(ownerCtx("a"), &pb.AddServerModRequest{Id: "fab", Source: "modrinth", ProjectId: "MAIN0001", Name: "Main\u202e"}); err != nil {
		t.Fatal(err)
	}
	var detail string
	for _, e := range as.inserted {
		if strings.Contains(e.Detail, "dependency") {
			detail = e.Detail
		}
	}
	if want := "modrinth DEP00001 (DEP00001) — added as a dependency of MAIN0001"; detail != want {
		t.Errorf("dependency audit detail = %q, want %q", detail, want)
	}
	if row, ok := modRow(t, svc, "fab", "DEP00001"); !ok || row.Name != "DEP00001" {
		t.Errorf("dependency row = %+v, want it named by its id", row)
	}
}

// A project title comes from the upstream and names a dependency row in the
// audit log (depAuditDetail) and in refusals; the same characters make it
// fall back to the project id.
func TestShownNameRefusesTextThatReordersTheLine(t *testing.T) {
	if got := shownName("Fabric API", "P7dR8mSH"); got != "Fabric API" {
		t.Errorf("plain title: %q", got)
	}
	for _, title := range []string{"", "Fabric\u202eAPI", "Fabric\u2029API", "Fabric\x00API"} {
		if got := shownName(title, "P7dR8mSH"); got != "P7dR8mSH" {
			t.Errorf("shownName(%q) = %q, want the fallback", title, got)
		}
	}
}
