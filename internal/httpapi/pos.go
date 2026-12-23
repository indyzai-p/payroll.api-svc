package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"indyzai/payroll/internal/workspace"
)

// POS reads the POS app on behalf of the signed-in user, with their own access token.
type POS interface {
	// Enabled reports whether the organization has the POS app.
	Enabled(ctx context.Context, token, tenant string) (bool, error)
	Operations(ctx context.Context, token, tenant, month string) (workspace.POSOperations, error)
}

type posClient struct {
	auth, api string
	client    http.Client
	mu        sync.Mutex
	cache     map[[32]byte]posAccess
}

type posAccess struct {
	enabled bool
	until   time.Time
}

// NewPOS uses the auth service's REST API to learn which apps an organization has, and the POS API.
func NewPOS(authURL, posURL string) POS {
	return &posClient{auth: strings.TrimRight(authURL, "/"), api: strings.TrimRight(posURL, "/"),
		client: http.Client{Timeout: 10 * time.Second}, cache: map[[32]byte]posAccess{}}
}

func (c *posClient) get(ctx context.Context, address, token, tenant string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set(tenantHeader, tenant)
	res, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusForbidden {
		return &workspace.Error{Status: http.StatusForbidden, Message: "POS allows this for store managers only."}
	}
	if res.StatusCode != http.StatusOK {
		return errors.New(req.URL.Path + ": " + res.Status)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(out)
}

func (c *posClient) Enabled(ctx context.Context, token, tenant string) (bool, error) {
	key := sha256.Sum256([]byte(token + "\x00" + tenant))
	c.mu.Lock()
	cached, ok := c.cache[key]
	c.mu.Unlock()
	if ok && time.Now().Before(cached.until) {
		return cached.enabled, nil
	}
	var apps []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	}
	if err := c.get(ctx, c.auth+"/api/v2/tenants/"+url.PathEscape(tenant)+"/applications", token, tenant, &apps); err != nil {
		return false, err
	}
	enabled := false
	for _, a := range apps {
		enabled = enabled || a.Name == "pos" && a.Status == "active"
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.cache) >= 1024 {
		clear(c.cache)
	}
	c.cache[key] = posAccess{enabled, time.Now().Add(time.Minute)}
	return enabled, nil
}

func (c *posClient) Operations(ctx context.Context, token, tenant, month string) (workspace.POSOperations, error) {
	var out workspace.POSOperations
	err := c.get(ctx, c.api+"/api/v1/hr/operations?month="+url.QueryEscape(month), token, tenant, &out)
	return out, err
}
