package main

// Carrying already-generated protocols over.
//
// A capture is not byte-reproducible: re-capturing 1.21.4 and 1.21.11 from
// Paper on 2026-09-23 gave the same packets with the same lengths and the same
// bytes, but in a different order inside Update Tags and some Registry Data
// packets (map iteration order on the server). Any single capture is coherent —
// the engine replays one capture as a whole, with that capture's own the_end
// index — but regenerating every protocol to add one new protocol would churn
// the blob of every protocol that already went through live QA, for nothing.
//
// So by default limbogen captures only the protocols it was asked for and
// carries every other protocol over from what is already in -out: ids and the
// dimension index parsed back out of ids_gen.go/gen.go, blobs read verbatim.
// -fresh restores the old behavior (emit only this run's protocols).

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
)

// readGenerated loads every protocol a previous run emitted into outDir. An
// outDir without ids_gen.go has nothing to carry over and is not an error.
func readGenerated(outDir string) ([]protoResult, error) {
	idsPath := filepath.Join(outDir, "ids_gen.go")
	if _, err := os.Stat(idsPath); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	fset := token.NewFileSet()
	idsFile, err := parser.ParseFile(fset, idsPath, nil, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", idsPath, err)
	}
	genPath := filepath.Join(outDir, "gen.go")
	genFile, err := parser.ParseFile(fset, genPath, nil, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", genPath, err)
	}

	idsLit, err := findMapLiteral(idsFile, "packetIDsByProtocol")
	if err != nil {
		return nil, fmt.Errorf("%s: %w", idsPath, err)
	}
	dimLit, err := findMapLiteral(genFile, "dimTypeIndexByProtocol")
	if err != nil {
		return nil, fmt.Errorf("%s: %w", genPath, err)
	}
	dims := make(map[int]int, len(dimLit.Elts))
	for _, elt := range dimLit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			return nil, fmt.Errorf("%s: dimTypeIndexByProtocol: unexpected element %T", genPath, elt)
		}
		proto, err := intLiteral(kv.Key)
		if err != nil {
			return nil, fmt.Errorf("%s: dimTypeIndexByProtocol key: %w", genPath, err)
		}
		idx, err := intLiteral(kv.Value)
		if err != nil {
			return nil, fmt.Errorf("%s: dimTypeIndexByProtocol[%d]: %w", genPath, proto, err)
		}
		dims[proto] = idx
	}

	var out []protoResult
	for _, elt := range idsLit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			return nil, fmt.Errorf("%s: packetIDsByProtocol: unexpected element %T", idsPath, elt)
		}
		proto, err := intLiteral(kv.Key)
		if err != nil {
			return nil, fmt.Errorf("%s: packetIDsByProtocol key: %w", idsPath, err)
		}
		ids, err := parsePacketIDs(kv.Value)
		if err != nil {
			return nil, fmt.Errorf("%s: protocol %d: %w", idsPath, proto, err)
		}
		dim, ok := dims[proto]
		if !ok {
			return nil, fmt.Errorf("protocol %d has packet ids but no dimTypeIndexByProtocol entry in %s", proto, genPath)
		}
		pre, err := os.ReadFile(filepath.Join(outDir, fmt.Sprintf("config_pre_%d.bin", proto)))
		if err != nil {
			return nil, fmt.Errorf("protocol %d: %w", proto, err)
		}
		post, err := os.ReadFile(filepath.Join(outDir, fmt.Sprintf("config_post_%d.bin", proto)))
		if err != nil {
			return nil, fmt.Errorf("protocol %d: %w", proto, err)
		}
		out = append(out, protoResult{Proto: proto, IDs: ids, DimTypeIndex: dim, Pre: pre, Post: post})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Proto < out[j].Proto })
	return out, nil
}

// findMapLiteral returns the composite literal assigned to the package-level
// var name.
func findMapLiteral(f *ast.File, name string) (*ast.CompositeLit, error) {
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, id := range vs.Names {
				if id.Name != name || i >= len(vs.Values) {
					continue
				}
				lit, ok := vs.Values[i].(*ast.CompositeLit)
				if !ok {
					return nil, fmt.Errorf("var %s is not a composite literal", name)
				}
				return lit, nil
			}
		}
	}
	return nil, fmt.Errorf("var %s not found", name)
}

// parsePacketIDs reads one PacketIDs{Field: n, ...} literal into packetTable
// order. Every packetTable field must be present: an entry generated before a
// field existed cannot be carried over, it has to be regenerated.
func parsePacketIDs(e ast.Expr) ([]int, error) {
	lit, ok := e.(*ast.CompositeLit)
	if !ok {
		return nil, fmt.Errorf("packet ids: unexpected %T", e)
	}
	ids := make([]int, len(packetTable))
	seen := make([]bool, len(packetTable))
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			return nil, fmt.Errorf("packet ids: unexpected element %T", elt)
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok {
			return nil, fmt.Errorf("packet ids: unexpected key %T", kv.Key)
		}
		idx, ok := fieldIndex[key.Name]
		if !ok {
			return nil, fmt.Errorf("packet ids: field %s is not in packetTable", key.Name)
		}
		v, err := intLiteral(kv.Value)
		if err != nil {
			return nil, fmt.Errorf("packet ids: %s: %w", key.Name, err)
		}
		ids[idx], seen[idx] = v, true
	}
	for i, ok := range seen {
		if !ok {
			return nil, fmt.Errorf("packet ids: no %s — regenerate this protocol", packetTable[i].Field)
		}
	}
	return ids, nil
}

func intLiteral(e ast.Expr) (int, error) {
	bl, ok := e.(*ast.BasicLit)
	if !ok || bl.Kind != token.INT {
		return 0, fmt.Errorf("expected an int literal, got %T", e)
	}
	n, err := strconv.ParseInt(bl.Value, 0, 32)
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// mergeResults returns existing with every protocol in fresh replacing (or
// adding to) it, sorted by protocol.
func mergeResults(existing, fresh []protoResult) []protoResult {
	byProto := make(map[int]protoResult, len(existing)+len(fresh))
	for _, r := range existing {
		byProto[r.Proto] = r
	}
	for _, r := range fresh {
		byProto[r.Proto] = r
	}
	out := make([]protoResult, 0, len(byProto))
	for _, r := range byProto {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Proto < out[j].Proto })
	return out
}

// checkPinned enforces that the pinned QA protocol is in the set about to be
// emitted — whether this run captured it or carried it over.
func checkPinned(results []protoResult) error {
	for _, r := range results {
		if r.Proto == pinnedProtocol {
			return nil
		}
	}
	return fmt.Errorf("pinned protocol %d would not be in the emitted set", pinnedProtocol)
}
