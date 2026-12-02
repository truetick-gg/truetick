package provision

import (
	"go/ast"
	"go/parser"
	"go/token"
	"sort"
	"testing"
)

// bannedOSFileOps are os-package functions that take a filesystem path BY NAME
// and therefore follow a symlink planted at that path (or at one of its parent
// components). A tenant runs arbitrary code as the game uid inside their own
// bind-mounted /data (custom jar/mod — see web/content/help/install-plugins-mods.md),
// so they can plant such a symlink at any FIXED path this package's root-owned
// writers and readers touch on every start and wake. If a migrated writer/reader
// used one of these on a <dataRoot>/<id> path, the read/write/chown would escape
// the data dir into another tenant's dir or the control-plane/agent filesystem
// (findings sec-01 / rest:sec-01). Every data-dir access must instead go through
// the jail (os.OpenRoot in jailfs.go), whose resolver refuses any component that
// escapes the root.
//
// os.OpenRoot is deliberately absent: it IS the jail primitive. This set is the
// path-by-name family, not file-descriptor methods (which cannot be redirected
// by a symlink once the fd is open through the root).
var bannedOSFileOps = map[string]bool{
	"ReadFile": true, "WriteFile": true, "Chown": true, "Lchown": true,
	"MkdirAll": true, "Mkdir": true, "Rename": true, "Create": true,
	"CreateTemp": true, "MkdirTemp": true,
	"OpenFile": true, "Open": true, "Remove": true, "RemoveAll": true,
	"Stat": true, "Lstat": true, "Symlink": true, "Readlink": true,
	"ReadDir": true, "Truncate": true, "Chmod": true, "Chtimes": true,
}

// bannedJailHelpers are this package's OWN path-by-name helpers that resolve a
// symlink the same way the bare os calls do: statOwner/chownFile called os.Stat/
// os.Chown, chownToDataOwner and atomicWriteOwned built on them. Inside a jailed
// body they are just as much of an escape as os.Chown, and a plain "os"-only
// scan would miss them (this is exactly what the base sources did — os.WriteFile
// was flagged but the chownFile/chownToDataOwner calls beside it were not). The
// jail carries its own root.Lchown seam, so a jailed body must use none of these.
// B02 deleted all but chownFile (kept for pumpkin.go until B03 jails it); the
// names stay banned so a helper re-introduced under one of them is caught too.
var bannedJailHelpers = map[string]bool{
	"statOwner": true, "chownFile": true, "chownToDataOwner": true, "atomicWriteOwned": true,
}

// jailedFuncs pins the FUNCTIONS in a file that B01 moved onto the jail while the
// rest of the file legitimately keeps bare os path-ops. provision.go is the only
// such file: it uses os.MkdirAll/os.RemoveAll/os.Stat elsewhere on the data ROOT
// itself (created outside the jail — a root cannot create itself) and on backup
// paths, so only the migrated functions are scoped in.
var jailedFuncs = map[string][]string{
	"provision.go": {"writeProxyProtocolPatch", "ResetWorld"},
}

// jailedWholeFiles are the files B01 and B02 fully migrated: NOTHING in them may
// reach a data-dir path outside the jail, so they are scanned whole rather than
// by named function. A new bare-os (or bare-helper) function added to any of them
// is then caught too — the function-scoped check could not see it. (transfers.go
// still declares the `chownFile = os.Chown` VALUE seam, a package-level var that
// no data-dir writer calls any more — pumpkin.go joined the jail in B03 — and a
// var is never scanned here.)
var jailedWholeFiles = []string{
	"installed.go", "levelname.go", "transfers.go", // B01
	"bedrock.go", "hardcore.go", "networkconfig.go", "networkreceipt.go", "preset.go", "voicechat.go", // B02
	"pumpkin.go", // B03
}

// TestJailedCallersUseNoBareOSFileOps is the package-level guard the batch spec
// asks for: it fails if any migrated writer/reader in internal/provision reaches
// a tenant data-dir path through a symlink-following os call (or one of this
// package's own symlink-following helpers) instead of the jail (findings sec-01
// / rest:sec-01). It runs on every OS (pure source parsing), so a re-introduced
// escape is caught by the ordinary `go test ./internal/provision` that the gate
// already runs — no privileged or Linux-only harness needed.
func TestJailedCallersUseNoBareOSFileOps(t *testing.T) {
	fset := token.NewFileSet()

	// Whole-file scan: every function body in these files must be jail-only.
	for _, file := range jailedWholeFiles {
		f, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		osName := osImportName(f)
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			for _, v := range bannedPathOpsIn(fn.Body, osName) {
				t.Errorf("%s: %s calls %s on a data-dir path — it must go through the jail (os.OpenRoot / jailfs.go), or a tenant symlink escapes the data dir (sec-01)",
					file, fn.Name.Name, v)
			}
		}
	}

	// Function-scoped scan: only the named functions in these files are jailed.
	files := make([]string, 0, len(jailedFuncs))
	for f := range jailedFuncs {
		files = append(files, f)
	}
	sort.Strings(files)
	for _, file := range files {
		want := map[string]bool{}
		for _, fn := range jailedFuncs[file] {
			want[fn] = true
		}
		f, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		osName := osImportName(f)
		seen := map[string]bool{}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || !want[fn.Name.Name] {
				continue
			}
			seen[fn.Name.Name] = true
			for _, v := range bannedPathOpsIn(fn.Body, osName) {
				t.Errorf("%s: %s calls %s on a data-dir path — it must go through the jail (os.OpenRoot / jailfs.go), or a tenant symlink escapes the data dir (sec-01)",
					file, fn.Name.Name, v)
			}
		}
		// A renamed or removed target must not silently drop its guard.
		for _, fn := range jailedFuncs[file] {
			if !seen[fn] {
				t.Errorf("%s: expected jailed function %q not found — update jailedFuncs if it was renamed, do not leave it unguarded", file, fn)
			}
		}
	}
}

// osImportName resolves the local identifier the file imports "os" under, so an
// aliased `import osx "os"` is matched too rather than slipping past a hard-coded
// "os". Returns "" if the file does not import os (nothing to match).
func osImportName(f *ast.File) string {
	for _, imp := range f.Imports {
		if imp.Path.Value != `"os"` {
			continue
		}
		if imp.Name != nil {
			return imp.Name.Name
		}
		return "os"
	}
	return ""
}

// bannedPathOpsIn returns a description of every banned CALL inside body, in
// source order: a `<os>.<bannedOp>(...)` selector call (os resolved to osName),
// or a bare `<helper>(...)` call to one of this package's symlink-following
// helpers. It matches call expressions only, so the `os.Chown` VALUE in the
// `chownFile = os.Chown` seam declaration would never register even if scoping
// changed.
func bannedPathOpsIn(body *ast.BlockStmt, osName string) []string {
	var hits []string
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			pkg, ok := fun.X.(*ast.Ident)
			if ok && osName != "" && pkg.Name == osName && bannedOSFileOps[fun.Sel.Name] {
				hits = append(hits, "bare "+osName+"."+fun.Sel.Name)
			}
		case *ast.Ident:
			if bannedJailHelpers[fun.Name] {
				hits = append(hits, "bare "+fun.Name)
			}
		}
		return true
	})
	return hits
}
