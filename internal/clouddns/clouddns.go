// Package clouddns manages per-server DNS A-records for region-less hostnames.
// It knows only "name -> ip"; the caller (internal/api) owns which server maps
// to which node IP. All records are DNS-only A-records (Minecraft is raw TCP).
package clouddns

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// markerPrefix is the fixed part of the ownership marker; MarkerFor appends the
// apex domain so each control-plane owns a distinct namespace.
const markerPrefix = "mchost-region-less"

// MarkerFor returns the ownership marker a control-plane serving `domain` stamps
// on every A-record it writes. It is a POSITIVE ownership marker: the reconciler's
// orphan sweep only ever deletes records carrying ITS OWN marker, so records this
// client never wrote (the "*" wildcard, ops subdomains, anything else in the zone)
// are structurally safe regardless of any denylist.
//
// The domain is part of the marker because one Cloudflare zone can be shared by
// several control-planes (truetick.gg covers dev.truetick.gg too). With a single
// shared marker each would treat the other's records as orphans — its own server
// list does not contain the other's servers — and delete them. Scoping by domain
// makes concurrent control-planes on one zone safe.
func MarkerFor(domain string) string { return markerPrefix + ":" + domain }

// AliasPinComment marks an A record pinned for a name that is NOT a server's
// primary — a legacy per-node alias repointed by a node move, or a rename's
// held former primary (ADR-0083). ReconcileDNS's orphan sweep deletes only
// records carrying its own marker, so a pin survives it by construction.
const AliasPinComment = "mchost-alias-pin"

// Record is one A-record as seen by the caller.
type Record struct {
	ID, Name, Content string
	// Comment is the Cloudflare record comment; equals the writing client's
	// Marker() for records it owns, empty (or another control-plane's marker)
	// otherwise.
	Comment string
}

// Client is the DNS control surface used by the control-plane.
type Client interface {
	// UpsertA idempotently ensures an A-record name->ip exists (create or update),
	// stamped with this client's Marker.
	UpsertA(ctx context.Context, name, ip string) error
	// UpsertAWithComment is UpsertA with a caller-chosen comment instead of
	// this client's Marker. Used for records the orphan sweep must NOT own:
	// the sweep deletes marked records that are not in its live set, and the
	// live set holds primary hostnames only, so a marked alias pin would be
	// swept on the next tick.
	UpsertAWithComment(ctx context.Context, name, ip, comment string) error
	// DeleteA removes the A-record for name; a missing record is success.
	DeleteA(ctx context.Context, name string) error
	// ListA returns every A-record in the managed zone.
	ListA(ctx context.Context) ([]Record, error)
	// Marker is the ownership marker this client stamps; "" means the client
	// manages nothing (Noop) and callers must not sweep.
	Marker() string
}

// Noop satisfies Client without touching any external DNS (dev / no token).
type Noop struct{}

func (Noop) UpsertA(context.Context, string, string) error                    { return nil }
func (Noop) UpsertAWithComment(context.Context, string, string, string) error { return nil }
func (Noop) DeleteA(context.Context, string) error                            { return nil }
func (Noop) ListA(context.Context) ([]Record, error)                          { return nil, nil }

// Marker returns "" — a Noop owns no records, so nothing may ever be swept on
// its behalf.
func (Noop) Marker() string { return "" }

// Compile-time proof that the concrete types satisfy Client.
var (
	_ Client = Noop{}
	_ Client = (*Cloudflare)(nil)
)

const defaultBase = "https://api.cloudflare.com/client/v4"

// Cloudflare talks to the Cloudflare DNS API v4 for one zone.
type Cloudflare struct {
	zoneID string
	token  string
	base   string
	marker string
	hc     *http.Client
}

// NewCloudflare builds a client for one zone. base "" uses the public API.
// marker is the ownership marker stamped on every record this client writes —
// build it with MarkerFor(domain) so control-planes sharing a zone stay isolated.
func NewCloudflare(zoneID, token, base, marker string) *Cloudflare {
	if base == "" {
		base = defaultBase
	}
	return &Cloudflare{zoneID: zoneID, token: token, base: base, marker: marker, hc: &http.Client{Timeout: 15 * time.Second}}
}

// Marker returns the ownership marker this client stamps.
func (c *Cloudflare) Marker() string { return c.marker }

type cfRecord struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Content string `json:"content"`
	Type    string `json:"type"`
	Comment string `json:"comment"`
}

type cfListResp struct {
	Success bool       `json:"success"`
	Errors  []cfError  `json:"errors"`
	Result  []cfRecord `json:"result"`
}

type cfOneResp struct {
	Success bool      `json:"success"`
	Errors  []cfError `json:"errors"`
	Result  cfRecord  `json:"result"`
}

type cfError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// cfEnvelope is the common success/errors wrapper on every Cloudflare v4 reply.
// Cloudflare can answer HTTP 200 with success=false on logical/validation
// failures, so the status code alone is not enough to know a call worked.
type cfEnvelope struct {
	Success bool      `json:"success"`
	Errors  []cfError `json:"errors"`
}

func (c *Cloudflare) UpsertA(ctx context.Context, name, ip string) error {
	return c.upsert(ctx, name, ip, c.marker)
}

// UpsertAWithComment is UpsertA with a caller-chosen comment instead of this
// client's Marker. Used for records the orphan sweep must NOT own: the sweep
// deletes marked records that are not in its live set, and the live set holds
// primary hostnames only, so a marked alias pin would be swept on the next
// tick.
func (c *Cloudflare) UpsertAWithComment(ctx context.Context, name, ip, comment string) error {
	return c.upsert(ctx, name, ip, comment)
}

// upsert is the shared body of UpsertA and UpsertAWithComment: they differ
// only in which comment gets stamped on the record.
func (c *Cloudflare) upsert(ctx context.Context, name, ip, comment string) error {
	existing, err := c.findByName(ctx, name)
	if err != nil {
		return err
	}
	body := map[string]any{"type": "A", "name": name, "content": ip, "ttl": 60, "proxied": false, "comment": comment}
	if existing == nil {
		var resp cfOneResp
		return c.do(ctx, http.MethodPost, "/zones/"+c.zoneID+"/dns_records", body, &resp)
	}
	if existing.Content == ip && existing.Comment == comment {
		return nil // already correct AND already carrying the intended comment
	}
	// Falls through to PATCH when only the comment drifted (e.g. a record written
	// by an older release under the unscoped marker): without re-stamping, the
	// sweep would never recognise it as ours and the orphan would leak forever.
	var resp cfOneResp
	return c.do(ctx, http.MethodPatch, "/zones/"+c.zoneID+"/dns_records/"+existing.ID, body, &resp)
}

func (c *Cloudflare) DeleteA(ctx context.Context, name string) error {
	existing, err := c.findByName(ctx, name)
	if err != nil {
		return err
	}
	if existing == nil {
		return nil // already gone — success
	}
	var resp cfOneResp
	return c.do(ctx, http.MethodDelete, "/zones/"+c.zoneID+"/dns_records/"+existing.ID, nil, &resp)
}

func (c *Cloudflare) ListA(ctx context.Context) ([]Record, error) {
	var resp cfListResp
	q := "?type=A&per_page=1000"
	if err := c.do(ctx, http.MethodGet, "/zones/"+c.zoneID+"/dns_records"+q, nil, &resp); err != nil {
		return nil, err
	}
	out := make([]Record, 0, len(resp.Result))
	for _, r := range resp.Result {
		out = append(out, Record{ID: r.ID, Name: r.Name, Content: r.Content, Comment: r.Comment})
	}
	return out, nil
}

func (c *Cloudflare) findByName(ctx context.Context, name string) (*Record, error) {
	var resp cfListResp
	q := "?type=A&name=" + url.QueryEscape(name)
	if err := c.do(ctx, http.MethodGet, "/zones/"+c.zoneID+"/dns_records"+q, nil, &resp); err != nil {
		return nil, err
	}
	if len(resp.Result) == 0 {
		return nil, nil
	}
	r := resp.Result[0]
	return &Record{ID: r.ID, Name: r.Name, Content: r.Content}, nil
}

// do issues one request with up to 3 attempts on transport / 5xx errors.
func (c *Cloudflare) do(ctx context.Context, method, path string, body any, out any) error {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.base+path, rdr)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := c.hc.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("cloudflare %s %s: status %d: %s", method, path, resp.StatusCode, data)
			continue
		}
		if resp.StatusCode >= 400 {
			return fmt.Errorf("cloudflare %s %s: status %d: %s", method, path, resp.StatusCode, data)
		}
		// HTTP was fine, but Cloudflare can still report a logical failure via
		// the envelope (200 + success=false). Treat that as a terminal error;
		// it is not transient, so it does NOT get retried.
		if len(data) > 0 {
			var env cfEnvelope
			if err := json.Unmarshal(data, &env); err != nil {
				return err
			}
			if !env.Success {
				return fmt.Errorf("cloudflare %s %s: api error: %v", method, path, env.Errors)
			}
		}
		if out != nil && len(data) > 0 {
			if err := json.Unmarshal(data, out); err != nil {
				return err
			}
		}
		return nil
	}
	return lastErr
}
