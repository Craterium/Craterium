package addons

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

// Hit is one search result or the head of a project page.
type Hit struct {
	Source      string    `json:"source"`
	ID          string    `json:"id"` // Modrinth project id, Hangar slug
	Slug        string    `json:"slug"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Author      string    `json:"author"`
	Icon        string    `json:"icon"` // panel image proxy path, or ""
	Downloads   int64     `json:"downloads"`
	Updated     time.Time `json:"updated"`
	Categories  []string  `json:"categories"`
	URL         string    `json:"url"` // the project's page on Modrinth or Hangar
}

type SearchQuery struct {
	Query    string
	Category string
	Sort     string // relevance, downloads, updated, newest
	All      bool   // also projects for other versions
	Offset   int
	Limit    int
}

type SearchResult struct {
	Hits  []Hit `json:"hits"`
	Total int   `json:"total"`
}

type Link struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type Project struct {
	Hit
	Body    []Block `json:"body"`
	Links   []Link  `json:"links"`
	License string  `json:"license"`
}

// File is the jar of a version. URL and hashes stay on the panel: the browser
// only names the version to install and the panel looks it up again.
type File struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	URL    string `json:"-"`
	SHA1   string `json:"-"`
	SHA256 string `json:"-"`
	SHA512 string `json:"-"`
	// External: the file is hosted elsewhere and cannot be installed here.
	External string `json:"external,omitempty"`
}

type Dep struct {
	Source    string `json:"source"`
	ProjectID string `json:"project_id,omitempty"`
	VersionID string `json:"version_id,omitempty"`
	Name      string `json:"name,omitempty"` // Hangar: plugin name
	Required  bool   `json:"required"`
	External  string `json:"external,omitempty"`
}

type Version struct {
	Source       string    `json:"source"`
	ProjectID    string    `json:"project_id"`
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	Number       string    `json:"number"`
	Channel      string    `json:"channel"` // release, beta, alpha (Modrinth) or the Hangar channel
	Published    time.Time `json:"published"`
	Downloads    int64     `json:"downloads"`
	GameVersions []string  `json:"game_versions"`
	Loaders      []string  `json:"loaders"`
	Compatible   bool      `json:"compatible"`
	File         *File     `json:"file"`
	Deps         []Dep     `json:"deps"`
}

// Error is an answer from Modrinth or Hangar that the user should see.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

// ErrNotFound: no such project or version.
var ErrNotFound = &Error{Status: http.StatusNotFound, Message: "Not found on the plugin site."}

// Client talks to Modrinth and Hangar. Answers are cached for a few minutes.
type Client struct {
	ModrinthURL string
	HangarURL   string
	http        *http.Client
	ua          string

	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	body []byte
	exp  time.Time
}

const (
	maxAnswer    = 16 << 20
	maxCacheKeys = 2000
)

// New makes a client; version goes into the User-Agent both sites ask for.
func New(version string) *Client {
	return &Client{
		ModrinthURL: "https://api.modrinth.com/v2",
		HangarURL:   "https://hangar.papermc.io/api/v1",
		http:        &http.Client{Timeout: 20 * time.Second},
		ua:          "Craterium/" + version + " (+https://github.com/Craterium/Craterium)",
		cache:       map[string]cached{},
	}
}

// UserAgent is what the client sends.
func (c *Client) UserAgent() string { return c.ua }

// SetHTTPClient replaces the HTTP client (tests).
func (c *Client) SetHTTPClient(h *http.Client) { c.http = h }

func (c *Client) cached(key string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.cache[key]
	if !ok || time.Now().After(e.exp) {
		return nil, false
	}
	return e.body, true
}

func (c *Client) store(key string, body []byte, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.cache) >= maxCacheKeys {
		now := time.Now()
		for k, e := range c.cache {
			if now.After(e.exp) || len(c.cache) >= maxCacheKeys {
				delete(c.cache, k)
			}
		}
	}
	c.cache[key] = cached{body: body, exp: time.Now().Add(ttl)}
}

// do sends a request and decodes the JSON answer into out. GETs are cached
// for ttl; body (JSON) makes it a POST, cached under key when ttl > 0.
func (c *Client) do(ctx context.Context, url string, body any, ttl time.Duration, out any) error {
	key := url
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return err
		}
		key += "\n" + string(payload)
	}
	if b, ok := c.cached(key); ok && ttl > 0 {
		return json.Unmarshal(b, out)
	}
	method := http.MethodGet
	var rd io.Reader
	if body != nil {
		method, rd = http.MethodPost, bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", c.ua)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return &Error{Status: http.StatusBadGateway, Message: "The plugin site is not reachable from the panel: " + unwrapNet(err) + "."}
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return &Error{Status: http.StatusBadGateway, Message: "The plugin site did not answer completely."}
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return ErrNotFound
	case resp.StatusCode == http.StatusTooManyRequests:
		return &Error{Status: http.StatusServiceUnavailable, Message: "The plugin site asks us to slow down. Try again in a minute."}
	case resp.StatusCode != http.StatusOK:
		return &Error{Status: http.StatusBadGateway, Message: fmt.Sprintf("The plugin site answered %s.", resp.Status)}
	case len(b) > maxAnswer:
		return &Error{Status: http.StatusBadGateway, Message: "The plugin site's answer is too large."}
	}
	if err := json.Unmarshal(b, out); err != nil {
		return &Error{Status: http.StatusBadGateway, Message: "The plugin site sent something unexpected."}
	}
	if ttl > 0 {
		c.store(key, b, ttl)
	}
	return nil
}

func unwrapNet(err error) string {
	for {
		u := errors.Unwrap(err)
		if u == nil {
			return err.Error()
		}
		err = u
	}
}
