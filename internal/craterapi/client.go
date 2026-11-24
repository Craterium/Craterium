// Package craterapi talks to a Craterium API instance (github.com/Craterium/API),
// which resolves server software such as Paper, Fabric or Velocity.
package craterapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

type Client struct {
	http      *http.Client
	userAgent string

	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	at   time.Time
	list []Software
}

func New(version string) *Client {
	return &Client{
		http:      &http.Client{Timeout: 10 * time.Second},
		userAgent: "craterium-panel/" + version + " (+https://github.com/Craterium/Craterium)",
		cache:     map[string]cached{},
	}
}

// Instance is the subset of GET /v1 the panel uses.
type Instance struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Software is the subset of GET /v1/software items the panel uses.
type Software struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Category  string `json:"category"`
	Lifecycle struct {
		Status string `json:"status"`
	} `json:"lifecycle"`
	License struct {
		Family string `json:"family"`
		Name   string `json:"name"`
	} `json:"license"`
	Method             string `json:"method"`
	DownloadsAvailable bool   `json:"downloads_available"`
}

// Probe checks that baseURL is a Craterium API and returns its instance info and software.
func (c *Client) Probe(ctx context.Context, baseURL string) (*Instance, []Software, error) {
	var inst Instance
	if err := c.get(ctx, baseURL+"/v1", &inst); err != nil {
		return nil, nil, err
	}
	if inst.Name != "craterium-api" {
		return nil, nil, errors.New("this URL does not look like a Craterium API (GET /v1 has no name \"craterium-api\")")
	}
	list, err := c.fetchSoftware(ctx, baseURL)
	if err != nil {
		return &inst, nil, err
	}
	return &inst, list, nil
}

// Software returns the software list, cached for five minutes per base URL.
func (c *Client) Software(ctx context.Context, baseURL string) ([]Software, error) {
	c.mu.Lock()
	if e, ok := c.cache[baseURL]; ok && time.Since(e.at) < 5*time.Minute {
		c.mu.Unlock()
		return e.list, nil
	}
	c.mu.Unlock()
	return c.fetchSoftware(ctx, baseURL)
}

func (c *Client) fetchSoftware(ctx context.Context, baseURL string) ([]Software, error) {
	var out []Software
	next := baseURL + "/v1/software?limit=100"
	for page := 0; next != "" && page < 20; page++ {
		var resp struct {
			Items      []Software `json:"items"`
			NextCursor string     `json:"next_cursor"`
		}
		if err := c.get(ctx, next, &resp); err != nil {
			return nil, err
		}
		out = append(out, resp.Items...)
		next = ""
		if resp.NextCursor != "" {
			next = baseURL + "/v1/software?limit=100&cursor=" + resp.NextCursor
		}
	}
	c.mu.Lock()
	c.cache[baseURL] = cached{at: time.Now(), list: out}
	c.mu.Unlock()
	return out, nil
}

func (c *Client) get(ctx context.Context, url string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", url, res.Status)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(v)
}
