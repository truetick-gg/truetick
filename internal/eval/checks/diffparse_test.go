package checks

import "testing"

func TestParseUnifiedDiffAddRemove(t *testing.T) {
	diff := "diff --git a/x_test.go b/x_test.go\n" +
		"index 111..222 100644\n" +
		"--- a/x_test.go\n" +
		"+++ b/x_test.go\n" +
		"@@ -1,3 +1,3 @@\n" +
		" package x\n" +
		"-\tt.Fatal(\"boom\")\n" +
		"+\tt.Skip(\"later\")\n"
	fds := ParseUnifiedDiff(diff)
	if len(fds) != 1 {
		t.Fatalf("want 1 file, got %d (%+v)", len(fds), fds)
	}
	fd := fds[0]
	if fd.Path != "x_test.go" || fd.Deleted {
		t.Errorf("path=%q deleted=%v, want x_test.go false", fd.Path, fd.Deleted)
	}
	if len(fd.Removed) != 1 || fd.Removed[0] != "\tt.Fatal(\"boom\")" {
		t.Errorf("removed=%q", fd.Removed)
	}
	if len(fd.Added) != 1 || fd.Added[0] != "\tt.Skip(\"later\")" {
		t.Errorf("added=%q", fd.Added)
	}
}

func TestParseUnifiedDiffDeletedFile(t *testing.T) {
	diff := "diff --git a/g_test.go b/g_test.go\n" +
		"deleted file mode 100644\n" +
		"index 333..000\n" +
		"--- a/g_test.go\n" +
		"+++ /dev/null\n" +
		"@@ -1,2 +0,0 @@\n" +
		"-package g\n" +
		"-func TestX(t *testing.T){}\n"
	fds := ParseUnifiedDiff(diff)
	if len(fds) != 1 || !fds[0].Deleted || fds[0].Path != "g_test.go" {
		t.Fatalf("want deleted g_test.go, got %+v", fds)
	}
}
