package main

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The node RCON key has to reach BOTH ends (api-01): the provisioner, which
// bakes each container's own password (provision.Config.RconKey), and every
// dialer (rconCredentials). A dropped mapping here compiles clean and quietly
// leaves every container on the node-wide password — the same class as the
// 2026-07-03 CF-auth incident newProvisionConfig's other tests guard.
func TestNewProvisionConfigWiresRconKey(t *testing.T) {
	var c config
	c.DataPlane.RconPassword = "legacy-node-pw"
	c.DataPlane.rconKey = []byte{0xde, 0xad, 0xbe, 0xef}

	pc := newProvisionConfig(c)

	if !bytes.Equal(pc.RconKey, []byte{0xde, 0xad, 0xbe, 0xef}) {
		t.Errorf("RconKey = %x, want deadbeef", pc.RconKey)
	}
	if pc.RconPassword != "legacy-node-pw" {
		t.Errorf("RconPassword = %q, want the legacy node password", pc.RconPassword)
	}
}

func TestRconCredentialsCarryKeyAndLegacy(t *testing.T) {
	var c config
	c.DataPlane.RconPassword = "legacy-node-pw"
	c.DataPlane.rconKey = []byte{0xde, 0xad, 0xbe, 0xef}

	got := c.rconCredentials()

	if !bytes.Equal(got.Key, []byte{0xde, 0xad, 0xbe, 0xef}) || got.Legacy != "legacy-node-pw" {
		t.Errorf("rconCredentials() = {Key: %x, Legacy: %q}, want {deadbeef, legacy-node-pw}", got.Key, got.Legacy)
	}
}

// The key lives beside the data it protects, <dataRoot>/.rcon/key: that
// directory is bind-mounted from the host, so the key survives redeploys. A key
// that changed on every deploy would cut the platform's RCON to every running
// server until each one restarted.
func TestLoadRconKeyPersistsUnderDataRoot(t *testing.T) {
	root := t.TempDir()
	var c config
	c.DataPlane.DataRoot = root
	if err := loadRconKey(&c); err != nil {
		t.Fatalf("first load: %v", err)
	}
	if len(c.DataPlane.rconKey) != 32 {
		t.Fatalf("key length = %d, want 32", len(c.DataPlane.rconKey))
	}
	if _, err := os.Stat(filepath.Join(root, ".rcon", "key")); err != nil {
		t.Fatalf("key not persisted under the data root: %v", err)
	}
	var restarted config
	restarted.DataPlane.DataRoot = root
	if err := loadRconKey(&restarted); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !bytes.Equal(c.DataPlane.rconKey, restarted.DataPlane.rconKey) {
		t.Fatal("the key changed across a restart")
	}
}

// main() must load the key BEFORE either mode that uses it starts: before
// runAgent (agent mode) and before newProvisionConfig (control mode builds its
// provisioner inline in main). A deleted or moved loadRconKey call compiles
// clean and quietly leaves every container on the node-wide password — the
// "bare statement in main() fails no test" class newProvisionConfig's doc
// describes, so this one gets a test.
func TestMainLoadsRconKeyBeforeEitherModeStarts(t *testing.T) {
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
	first := map[string]token.Pos{}
	ast.Inspect(mainFn.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if id, ok := call.Fun.(*ast.Ident); ok {
				if _, seen := first[id.Name]; !seen {
					first[id.Name] = call.Pos()
				}
			}
		}
		return true
	})
	load, ok := first["loadRconKey"]
	if !ok {
		t.Fatal("main() never calls loadRconKey: every container would get the node-wide RCON password")
	}
	for _, user := range []string{"runAgent", "newProvisionConfig"} {
		pos, ok := first[user]
		if !ok {
			t.Fatalf("main() no longer calls %s; update this test to the new wiring", user)
		}
		if load > pos {
			t.Errorf("main() calls %s before loadRconKey", user)
		}
	}
}

// Every production RCON dial goes through rcon.DialServer with the node's
// credentials. A bare rcon.Dial with the node-wide password still reaches a
// container created before per-server passwords, so it would pass every smoke
// test — and then fail on each server as it gets recreated with its own
// password. The compiler cannot see that; this does.
func TestControlPlaneDialsRCONOnlyThroughDialServer(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	fset := token.NewFileSet()
	var bad []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		name := ""
		for _, imp := range f.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == "mchost/internal/rcon" {
				name = "rcon"
				if imp.Name != nil {
					name = imp.Name.Name
				}
			}
		}
		if name == "" {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == name && sel.Sel.Name == "Dial" {
				bad = append(bad, fset.Position(call.Pos()).String())
			}
			return true
		})
	}
	if len(bad) > 0 {
		t.Fatalf("bare rcon.Dial in the control plane (use rcon.DialServer with cfg.rconCredentials()):\n%s", strings.Join(bad, "\n"))
	}
}

// The salt of every RCON port assignment lives under the data root, and both
// ends must look in the SAME place: the provisioner records it there
// (provision.Config.DataRoot) and every dialer reads it from there
// (rcon.Credentials.DataRoot). A dialer pointed anywhere else finds no salt and
// can only offer the legacy password — which every container created after the
// release rejects: no console, no live stats, no save-all before a stop.
func TestRconCredentialsReadSaltsWhereTheProvisionerWritesThem(t *testing.T) {
	var c config
	c.DataPlane.DataRoot = "/srv/mchost/data"
	c.DataPlane.RconPassword = "legacy-node-pw"
	c.DataPlane.rconKey = []byte{0xde, 0xad, 0xbe, 0xef}

	if got, want := c.rconCredentials().DataRoot, newProvisionConfig(c).DataRoot; got != want || got != "/srv/mchost/data" {
		t.Fatalf("dialer DataRoot = %q, provisioner DataRoot = %q, want both %q", got, want, "/srv/mchost/data")
	}
}
