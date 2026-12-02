package registry

import "mchost/internal/store"

// NewMemStoreForTest hands the in-memory ServerStore the in-package tests use
// to the external registry_test package. specpush_wire_test.go needs it there:
// it drives the real clustersvc wire conversion, and clustersvc imports this
// package, so an in-package test cannot import it back.
func NewMemStoreForTest(rows map[string]store.Server) ServerStore {
	return &memStore{m: rows}
}
