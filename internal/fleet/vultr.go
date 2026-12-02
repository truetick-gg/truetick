package fleet

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// VultrProvider provisions Vultr bare-metal instances (the high-single-core
// path). user_data is base64-encoded; Image is the integer os_id.
type VultrProvider struct {
	base         string
	token        string
	tag          string
	client       *http.Client
	pollInterval time.Duration
	pollMax      int
}

var _ Provider = (*VultrProvider)(nil)

func NewVultrProvider(base, token, tag string) *VultrProvider {
	if base == "" {
		base = "https://api.vultr.com"
	}
	return &VultrProvider{base: base, token: token, tag: tag, client: newHTTPClient(), pollInterval: 5 * time.Second, pollMax: 120}
}

func (p *VultrProvider) Name() string { return "vultr" }

type vultrBM struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	MainIP string `json:"main_ip"`
	Tag    string `json:"tag"`
}

func (p *VultrProvider) CreateNode(ctx context.Context, spec NodeSpec) (CloudInstance, error) {
	osID, err := strconv.Atoi(spec.Image)
	if err != nil {
		return CloudInstance{}, fmt.Errorf("vultr: Image must be an integer os_id, got %q: %w", spec.Image, err)
	}
	tag := ""
	if len(spec.Tags) > 0 {
		tag = spec.Tags[0]
	}
	body := map[string]any{
		"region":    spec.Region,
		"plan":      spec.Size,
		"os_id":     osID,
		"label":     spec.Name,
		"tag":       tag,
		"user_data": base64.StdEncoding.EncodeToString([]byte(spec.UserData)),
	}
	var created struct {
		BareMetal vultrBM `json:"bare_metal"`
	}
	if err := httpDo(ctx, p.client, http.MethodPost, p.base+"/v2/bare-metals", p.token, body, &created); err != nil {
		return CloudInstance{}, err
	}
	if created.BareMetal.ID == "" {
		return CloudInstance{}, fmt.Errorf("vultr: create returned no instance id")
	}
	id := created.BareMetal.ID
	for i := 0; i < p.pollMax; i++ {
		var got struct {
			BareMetal vultrBM `json:"bare_metal"`
		}
		if err := httpDo(ctx, p.client, http.MethodGet, p.base+"/v2/bare-metals/"+id, p.token, nil, &got); err != nil {
			return CloudInstance{InstanceID: id}, err
		}
		bm := got.BareMetal
		if bm.Status == "active" && bm.MainIP != "" && bm.MainIP != "0.0.0.0" {
			return CloudInstance{InstanceID: id, PublicIP: bm.MainIP, Status: "active"}, nil
		}
		select {
		case <-ctx.Done():
			return CloudInstance{InstanceID: id}, ctx.Err()
		case <-time.After(p.pollInterval):
		}
	}
	return CloudInstance{InstanceID: id}, fmt.Errorf("bare-metal %s did not become active in time", id)
}

func (p *VultrProvider) DestroyNode(ctx context.Context, instanceID string) error {
	return httpDo(ctx, p.client, http.MethodDelete, p.base+"/v2/bare-metals/"+instanceID, p.token, nil, nil)
}

func (p *VultrProvider) ListNodes(ctx context.Context) ([]CloudInstance, error) {
	var resp struct {
		BareMetals []vultrBM `json:"bare_metals"`
	}
	if err := httpDo(ctx, p.client, http.MethodGet, p.base+"/v2/bare-metals", p.token, nil, &resp); err != nil {
		return nil, err
	}
	out := make([]CloudInstance, 0, len(resp.BareMetals))
	for _, bm := range resp.BareMetals {
		if bm.Tag != p.tag { // Vultr list isn't tag-filterable server-side; filter here.
			continue
		}
		out = append(out, CloudInstance{InstanceID: bm.ID, PublicIP: bm.MainIP, Status: bm.Status})
	}
	return out, nil
}
