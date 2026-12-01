package addons

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Hangar API v1: https://hangar.papermc.io/api-docs

type hProject struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Namespace struct {
		Owner string `json:"owner"`
		Slug  string `json:"slug"`
	} `json:"namespace"`
	Stats struct {
		Downloads int64 `json:"downloads"`
	} `json:"stats"`
	Category    string `json:"category"`
	Description string `json:"description"`
	LastUpdated string `json:"lastUpdated"`
	AvatarURL   string `json:"avatarUrl"`
	Settings    struct {
		Links []struct {
			Links []struct {
				Name string `json:"name"`
				URL  string `json:"url"`
			} `json:"links"`
		} `json:"links"`
		License struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"license"`
	} `json:"settings"`
}

type hDownload struct {
	FileInfo *struct {
		Name       string `json:"name"`
		SizeBytes  int64  `json:"sizeBytes"`
		SHA256Hash string `json:"sha256Hash"`
	} `json:"fileInfo"`
	ExternalURL string `json:"externalUrl"`
	DownloadURL string `json:"downloadUrl"`
}

type hVersion struct {
	ID        int64  `json:"id"`
	ProjectID int64  `json:"projectId"`
	Name      string `json:"name"`
	CreatedAt string `json:"createdAt"`
	Stats     struct {
		TotalDownloads int64 `json:"totalDownloads"`
	} `json:"stats"`
	Channel struct {
		Name string `json:"name"`
	} `json:"channel"`
	Downloads          map[string]hDownload `json:"downloads"`
	PluginDependencies map[string][]struct {
		Name        string `json:"name"`
		ProjectID   *int64 `json:"projectId"`
		Required    bool   `json:"required"`
		ExternalURL string `json:"externalUrl"`
	} `json:"pluginDependencies"`
	PlatformDependencies map[string][]string `json:"platformDependencies"`
}

// validVersionName: Hangar version names go into a URL path.
func validVersionName(s string) bool {
	return s != "" && len(s) <= 100 && utf8.ValidString(s) && !strings.ContainsAny(s, "/\\?#%\x00") && s != "." && s != ".."
}

func (h hProject) hit() Hit {
	cat := []string{}
	if h.Category != "" {
		cat = append(cat, h.Category)
	}
	return Hit{
		Source: Hangar, ID: h.Namespace.Slug, Slug: h.Namespace.Slug, Title: h.Name, Description: h.Description, Author: h.Namespace.Owner,
		Icon: ImageURL(h.AvatarURL), Downloads: h.Stats.Downloads, Updated: modrinthTime(h.LastUpdated), Categories: cat,
		URL: "https://hangar.papermc.io/" + url.PathEscape(h.Namespace.Owner) + "/" + url.PathEscape(h.Namespace.Slug),
	}
}

func (c *Client) hangarSearch(ctx context.Context, p Platform, q SearchQuery) (*SearchResult, error) {
	v := url.Values{
		"limit":    {strconv.Itoa(min(q.Limit, 25))},
		"offset":   {strconv.Itoa(q.Offset)},
		"platform": {p.Hangar},
	}
	if q.Query != "" {
		v.Set("query", q.Query)
	}
	if p.GameVersion != "" && !q.All {
		v.Set("version", p.GameVersion)
	}
	if q.Category != "" {
		v.Set("category", q.Category)
	}
	switch q.Sort {
	case "downloads", "updated", "newest":
		v.Set("sort", "-"+q.Sort)
	default:
		if q.Query == "" {
			v.Set("sort", "-downloads")
		}
	}
	var res struct {
		Pagination struct {
			Count int `json:"count"`
		} `json:"pagination"`
		Result []hProject `json:"result"`
	}
	if err := c.do(ctx, c.HangarURL+"/projects?"+v.Encode(), nil, 5*time.Minute, &res); err != nil {
		return nil, err
	}
	out := &SearchResult{Hits: []Hit{}, Total: res.Pagination.Count}
	for _, h := range res.Result {
		out.Hits = append(out.Hits, h.hit())
	}
	return out, nil
}

func (c *Client) hangarProjectHead(ctx context.Context, id string) (*hProject, error) {
	if !ValidID(id) {
		return nil, ErrNotFound
	}
	var h hProject
	if err := c.do(ctx, c.HangarURL+"/projects/"+url.PathEscape(id), nil, 10*time.Minute, &h); err != nil {
		return nil, err
	}
	return &h, nil
}

func (c *Client) hangarProject(ctx context.Context, id string) (*Project, error) {
	h, err := c.hangarProjectHead(ctx, id)
	if err != nil {
		return nil, err
	}
	p := &Project{Hit: h.hit(), Links: []Link{}, License: cmpOr(h.Settings.License.Name, h.Settings.License.Type), Body: []Block{}}
	for _, g := range h.Settings.Links {
		for _, l := range g.Links {
			if safeHref(l.URL) != "" && len(p.Links) < 12 {
				p.Links = append(p.Links, Link{Name: l.Name, URL: l.URL})
			}
		}
	}
	if md, err := c.text(ctx, c.HangarURL+"/pages/main/"+url.PathEscape(h.Namespace.Slug), 10*time.Minute); err == nil {
		p.Body = Render(md)
	}
	return p, nil
}

// text fetches a plain-text answer (Hangar pages).
func (c *Client) text(ctx context.Context, u string, ttl time.Duration) (string, error) {
	if b, ok := c.cached(u); ok {
		return string(b), nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", c.ua)
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", &Error{Status: http.StatusBadGateway, Message: "The plugin site answered " + resp.Status + "."}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return "", err
	}
	c.store(u, b, ttl)
	return string(b), nil
}

func (h hVersion) version(p Platform, slug string) Version {
	v := Version{
		Source: Hangar, ProjectID: slug, ID: h.Name, Name: h.Name, Number: h.Name, Channel: h.Channel.Name,
		Published: modrinthTime(h.CreatedAt), Downloads: h.Stats.TotalDownloads, Deps: []Dep{}, Loaders: []string{},
		GameVersions: h.PlatformDependencies[p.Hangar],
	}
	if v.GameVersions == nil {
		v.GameVersions = []string{}
	}
	for plat := range h.Downloads {
		v.Loaders = append(v.Loaders, strings.ToLower(plat))
	}
	slices.Sort(v.Loaders)
	d, ok := h.Downloads[p.Hangar]
	v.Compatible = ok && (p.GameVersion == "" || slices.Contains(v.GameVersions, p.GameVersion))
	if ok {
		f := &File{External: d.ExternalURL}
		if d.FileInfo != nil {
			f.Name, f.Size, f.SHA256 = d.FileInfo.Name, d.FileInfo.SizeBytes, d.FileInfo.SHA256Hash
		}
		if d.DownloadURL != "" && f.SHA256 != "" {
			f.URL, f.External = d.DownloadURL, ""
		} else if f.External == "" {
			f.External = "https://hangar.papermc.io"
		}
		v.File = f
	}
	for _, dep := range h.PluginDependencies[p.Hangar] {
		x := Dep{Source: Hangar, Name: dep.Name, Required: dep.Required, External: dep.ExternalURL}
		if dep.ProjectID != nil {
			x.ProjectID = strconv.FormatInt(*dep.ProjectID, 10)
		}
		v.Deps = append(v.Deps, x)
	}
	return v
}

func (c *Client) hangarVersions(ctx context.Context, p Platform, slug string, all bool) ([]Version, error) {
	if !ValidID(slug) {
		return nil, ErrNotFound
	}
	v := url.Values{"limit": {"25"}, "platform": {p.Hangar}}
	if p.GameVersion != "" && !all {
		v.Set("platformVersion", p.GameVersion)
	}
	var res struct {
		Result []hVersion `json:"result"`
	}
	if err := c.do(ctx, c.HangarURL+"/projects/"+url.PathEscape(slug)+"/versions?"+v.Encode(), nil, 5*time.Minute, &res); err != nil {
		return nil, err
	}
	out := make([]Version, 0, len(res.Result))
	for _, h := range res.Result {
		out = append(out, h.version(p, slug))
	}
	return out, nil
}

func (c *Client) hangarVersion(ctx context.Context, p Platform, slug, name string) (*Version, error) {
	if !ValidID(slug) || !validVersionName(name) {
		return nil, ErrNotFound
	}
	var h hVersion
	if err := c.do(ctx, c.HangarURL+"/projects/"+url.PathEscape(slug)+"/versions/"+url.PathEscape(name), nil, 10*time.Minute, &h); err != nil {
		return nil, err
	}
	v := h.version(p, slug)
	return &v, nil
}
