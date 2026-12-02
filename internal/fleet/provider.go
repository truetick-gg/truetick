// Package fleet provisions and tears down auto-scaled agent nodes on cloud
// providers (ADR-0041). The Provider adapters are raw REST clients; the
// honesty invariant (dedicated-CPU only) is enforced by the F3c selection
// config, not here.
package fleet

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// CloudInstance is a provider-agnostic view of a provisioned machine.
type CloudInstance struct {
	InstanceID string
	PublicIP   string
	Status     string
}

// NodeSpec describes a machine to create. Region/Size/Image are provider
// identifiers: DO treats them as region/size/image slugs; Vultr uses Region +
// Size (as the plan) and parses Image as the integer os_id. Tags[0] is the
// fleet tag used to identify managed instances during reconcile-reap.
type NodeSpec struct {
	Name     string
	Region   string
	Size     string
	Image    string
	UserData string
	Tags     []string
}

// Provider is a cloud backend that can create/destroy/list fleet nodes.
type Provider interface {
	Name() string
	CreateNode(ctx context.Context, spec NodeSpec) (CloudInstance, error)
	DestroyNode(ctx context.Context, instanceID string) error
	ListNodes(ctx context.Context) ([]CloudInstance, error)
}

func newHTTPClient() *http.Client { return &http.Client{Timeout: 30 * time.Second} }

// httpDo performs a JSON request with bearer auth and decodes a 2xx body into
// out (out may be nil). Non-2xx yields an error including the status + body.
func httpDo(ctx context.Context, client *http.Client, method, url, token string, body any, out any) error {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rdr)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		return fmt.Errorf("%s %s: status %d: %s", method, url, res.StatusCode, string(b))
	}
	if out != nil {
		return json.NewDecoder(res.Body).Decode(out)
	}
	return nil
}
