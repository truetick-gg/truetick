package clouddns

import (
	"context"
	"sync"
)

// Fake is an in-memory Client for tests in other packages. It records calls so
// assertions can check that create/delete happened, and can be told to fail.
type Fake struct {
	mu       sync.Mutex
	marker   string
	Records  map[string]string // name -> ip
	Comments map[string]string // name -> comment (this Fake's marker for records it wrote; set directly to simulate foreign/legacy records)
	FailAll  bool              // when true, every mutating call returns errFake
	Upserts  []string          // names upserted, in order
	Deletes  []string          // names deleted, in order
}

// NewFake returns an in-memory Client stamping the given ownership marker —
// build it with MarkerFor(domain) so tests exercise the same scoping as prod.
func NewFake(marker string) *Fake {
	return &Fake{marker: marker, Records: map[string]string{}, Comments: map[string]string{}}
}

// Marker returns the ownership marker this Fake stamps.
func (f *Fake) Marker() string { return f.marker }

// Compile-time proof that *Fake satisfies Client.
var _ Client = (*Fake)(nil)

type errFake struct{}

func (errFake) Error() string { return "clouddns fake: forced failure" }

func (f *Fake) UpsertA(_ context.Context, name, ip string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.FailAll {
		return errFake{}
	}
	f.Records[name] = ip
	f.Comments[name] = f.marker // mirror the real client tagging its own writes
	f.Upserts = append(f.Upserts, name)
	return nil
}

// UpsertAWithComment is UpsertA with a caller-chosen comment instead of this
// Fake's marker — mirrors Cloudflare.UpsertAWithComment. The comment lands in
// Comments so tests can assert the alias pin never carries the sweep marker.
func (f *Fake) UpsertAWithComment(_ context.Context, name, ip, comment string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.FailAll {
		return errFake{}
	}
	f.Records[name] = ip
	f.Comments[name] = comment
	f.Upserts = append(f.Upserts, name)
	return nil
}

func (f *Fake) DeleteA(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.FailAll {
		return errFake{}
	}
	delete(f.Records, name)
	delete(f.Comments, name)
	f.Deletes = append(f.Deletes, name)
	return nil
}

func (f *Fake) ListA(context.Context) ([]Record, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Record, 0, len(f.Records))
	for n, ip := range f.Records {
		out = append(out, Record{Name: n, Content: ip, Comment: f.Comments[n]})
	}
	return out, nil
}
