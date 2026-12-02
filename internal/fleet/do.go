package fleet

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// DOProvider provisions DigitalOcean droplets.
type DOProvider struct {
	base         string
	token        string
	tag          string
	client       *http.Client
	pollInterval time.Duration
	pollMax      int
}

var _ Provider = (*DOProvider)(nil)

// NewDOProvider builds a DigitalOcean provider. base defaults to the public API.
func NewDOProvider(base, token, tag string) *DOProvider {
	if base == "" {
		base = "https://api.digitalocean.com"
	}
	return &DOProvider{base: base, token: token, tag: tag, client: newHTTPClient(), pollInterval: 5 * time.Second, pollMax: 60}
}

func (p *DOProvider) Name() string { return "do" }

type doDroplet struct {
	ID       int64  `json:"id"`
	Status   string `json:"status"`
	Networks struct {
		V4 []struct {
			IPAddress string `json:"ip_address"`
			Type      string `json:"type"`
		} `json:"v4"`
	} `json:"networks"`
}

func doPublicIP(d doDroplet) string {
	for _, n := range d.Networks.V4 {
		if n.Type == "public" {
			return n.IPAddress
		}
	}
	return ""
}

func (p *DOProvider) CreateNode(ctx context.Context, spec NodeSpec) (CloudInstance, error) {
	body := map[string]any{
		"name": spec.Name, "region": spec.Region, "size": spec.Size,
		"image": spec.Image, "user_data": spec.UserData, "tags": spec.Tags,
	}
	var created struct {
		Droplet doDroplet `json:"droplet"`
	}
	if err := httpDo(ctx, p.client, http.MethodPost, p.base+"/v2/droplets", p.token, body, &created); err != nil {
		return CloudInstance{}, err
	}
	if created.Droplet.ID == 0 {
		return CloudInstance{}, fmt.Errorf("do: create returned no droplet id")
	}
	id := fmt.Sprintf("%d", created.Droplet.ID)
	for i := 0; i < p.pollMax; i++ {
		var got struct {
			Droplet doDroplet `json:"droplet"`
		}
		if err := httpDo(ctx, p.client, http.MethodGet, p.base+"/v2/droplets/"+id, p.token, nil, &got); err != nil {
			return CloudInstance{InstanceID: id}, err
		}
		if ip := doPublicIP(got.Droplet); got.Droplet.Status == "active" && ip != "" {
			return CloudInstance{InstanceID: id, PublicIP: ip, Status: "active"}, nil
		}
		select {
		case <-ctx.Done():
			return CloudInstance{InstanceID: id}, ctx.Err()
		case <-time.After(p.pollInterval):
		}
	}
	return CloudInstance{InstanceID: id}, fmt.Errorf("droplet %s did not become active in time", id)
}

func (p *DOProvider) DestroyNode(ctx context.Context, instanceID string) error {
	return httpDo(ctx, p.client, http.MethodDelete, p.base+"/v2/droplets/"+instanceID, p.token, nil, nil)
}

func (p *DOProvider) ListNodes(ctx context.Context) ([]CloudInstance, error) {
	var resp struct {
		Droplets []doDroplet `json:"droplets"`
	}
	u := p.base + "/v2/droplets?tag_name=" + url.QueryEscape(p.tag)
	if err := httpDo(ctx, p.client, http.MethodGet, u, p.token, nil, &resp); err != nil {
		return nil, err
	}
	out := make([]CloudInstance, 0, len(resp.Droplets))
	for _, d := range resp.Droplets {
		out = append(out, CloudInstance{InstanceID: fmt.Sprintf("%d", d.ID), PublicIP: doPublicIP(d), Status: d.Status})
	}
	return out, nil
}
