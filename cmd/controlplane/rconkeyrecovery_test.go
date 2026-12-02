package main

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"testing"

	"mchost/internal/rcon"
)

// A damaged key file must not stop the process. On the control node a startup
// failure here takes the API, the panel and billing down with it, for the sake
// of one feature; a tenant who can make the platform overwrite that file
// (a symlink-following writer) could otherwise keep the control plane from
// coming back on the next deploy. The file is moved aside for forensics and a
// new key is made — the runbook's own manual recovery, done at once. The cost
// is RCON to the servers already running on the node until each one's next
// start recreates it with the new password.
func TestLoadRconKeyReplacesADamagedKey(t *testing.T) {
	root := t.TempDir()
	keyPath := rcon.KeyPath(root)
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	damaged := []byte("storage-type: mysql\n") // what a stray config write leaves
	if err := os.WriteFile(keyPath, damaged, 0o600); err != nil {
		t.Fatal(err)
	}

	var c config
	c.DataPlane.DataRoot = root
	if err := loadRconKey(&c); err != nil {
		t.Fatalf("loadRconKey over a damaged key: %v (want a new key, not a startup failure)", err)
	}
	if len(c.DataPlane.rconKey) != 32 {
		t.Fatalf("key length = %d, want 32", len(c.DataPlane.rconKey))
	}
	// The new key is what the next start loads, unchanged.
	again, err := rcon.LoadOrCreateKey(keyPath)
	if err != nil {
		t.Fatalf("the replacement key does not load: %v", err)
	}
	if !bytes.Equal(again, c.DataPlane.rconKey) {
		t.Fatal("the key on disk is not the key loadRconKey returned")
	}
	// The damaged file is kept beside it, byte for byte.
	aside, err := filepath.Glob(keyPath + ".damaged-*")
	if err != nil {
		t.Fatal(err)
	}
	if len(aside) != 1 {
		t.Fatalf("damaged key moved aside to %q, want exactly one %s.damaged-* file", aside, keyPath)
	}
	if b, err := os.ReadFile(aside[0]); err != nil || !bytes.Equal(b, damaged) {
		t.Fatalf("moved-aside file = %q (err %v), want the damaged content %q", b, err, damaged)
	}
}

// Only a DAMAGED key is replaced. A key that cannot be read at all (here: the
// path is a directory) says nothing about the key itself; making a new one on a
// read error would orphan every running server's password over what may be a
// passing disk problem. That stays a startup failure.
func TestLoadRconKeyStillFailsOnAnUnreadableKey(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(rcon.KeyPath(root), 0o700); err != nil { // a directory where the key file should be
		t.Fatal(err)
	}
	var c config
	c.DataPlane.DataRoot = root
	err := loadRconKey(&c)
	if err == nil {
		t.Fatal("loadRconKey succeeded over an unreadable key")
	}
	if errors.Is(err, rcon.ErrKeyDamaged) {
		t.Fatalf("an unreadable key was reported as damaged: %v", err)
	}
	if matches, _ := filepath.Glob(rcon.KeyPath(root) + ".damaged-*"); len(matches) != 0 {
		t.Fatalf("an unreadable key was moved aside: %q", matches)
	}
}

// Edge and front-proxy modes neither provision nor dial game containers, and
// may run on boxes without the data root at all (an edge box does not mount
// /srv/mchost/data). main() must return from both BEFORE it loads the RCON key:
// otherwise such a box creates <dataRoot>/.rcon/key it never uses, or dies on
// startup where that path is read-only or missing.
func TestMainReturnsFromEdgeAndFrontProxyBeforeLoadingTheRconKey(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "main.go", nil, 0)
	if err != nil {
		t.Fatalf("parse main.go: %v", err)
	}
	var mainFn *ast.FuncDecl
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "main" {
			mainFn = fn
		}
	}
	if mainFn == nil {
		t.Fatal("func main not found in main.go")
	}
	calls := func(n ast.Node, name string) bool {
		found := false
		ast.Inspect(n, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == name {
					found = true
				}
			}
			return !found
		})
		return found
	}
	var load token.Pos
	for _, stmt := range mainFn.Body.List {
		if calls(stmt, "loadRconKey") {
			load = stmt.Pos()
			break
		}
	}
	if load == token.NoPos {
		t.Fatal("main() never calls loadRconKey")
	}
	for _, mode := range []string{"runEdge", "runFrontProxy"} {
		var branch *ast.IfStmt
		for _, stmt := range mainFn.Body.List {
			if ifs, ok := stmt.(*ast.IfStmt); ok && calls(ifs.Body, mode) {
				branch = ifs
				break
			}
		}
		if branch == nil {
			t.Fatalf("main() has no top-level `if` branch calling %s; update this test to the new wiring", mode)
		}
		if branch.Pos() > load {
			t.Errorf("main() loads the RCON key before the %s branch: that mode must not touch <dataRoot>/.rcon", mode)
		}
		body := branch.Body.List
		if len(body) == 0 {
			t.Fatalf("%s branch is empty", mode)
		}
		if _, ok := body[len(body)-1].(*ast.ReturnStmt); !ok {
			t.Errorf("%s branch does not end in return: main() would fall through into loadRconKey", mode)
		}
	}
}
