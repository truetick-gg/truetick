package players

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

var ErrUnknownAccount = errors.New("unknown Minecraft account")

type Resolver struct {
	HTTP    *http.Client
	BaseURL string
}

func NewResolver() *Resolver {
	return &Resolver{
		HTTP:    &http.Client{Timeout: 8 * time.Second},
		BaseURL: "https://api.mojang.com",
	}
}

func (r *Resolver) Resolve(ctx context.Context, name string, onlineMode bool) (string, string, error) {
	if err := ValidateName(name); err != nil {
		return "", "", err
	}
	if !onlineMode {
		return OfflineUUID(name), name, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.BaseURL+"/users/profiles/minecraft/"+name, nil)
	if err != nil {
		return "", "", err
	}
	resp, err := r.HTTP.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		var p struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		if err := json.Unmarshal(body, &p); err != nil || len(p.ID) != 32 {
			return "", "", fmt.Errorf("mojang: bad profile response")
		}
		return dashUUID(p.ID), p.Name, nil
	case http.StatusNotFound, http.StatusNoContent:
		return "", "", ErrUnknownAccount
	default:
		return "", "", fmt.Errorf("mojang: status %d", resp.StatusCode)
	}
}

func dashUUID(u string) string {
	if len(u) != 32 {
		return u
	}
	return u[0:8] + "-" + u[8:12] + "-" + u[12:16] + "-" + u[16:20] + "-" + u[20:32]
}
