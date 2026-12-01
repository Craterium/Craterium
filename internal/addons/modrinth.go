package addons

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Modrinth API v2: https://docs.modrinth.com/api/

var idRe = regexp.MustCompile(`^[A-Za-z0-9_.\-]{1,80}$`)

// ValidID reports whether id can be a Modrinth id or slug, or a Hangar slug
// or version name, so it is safe in a URL path.
func ValidID(id string) bool { return idRe.MatchString(id) && id != "." && id != ".." }

type mHit struct {
	ProjectID         string   `json:"project_id"`
	Slug              string   `json:"slug"`
	Title             string   `json:"title"`
	Description       string   `json:"description"`
	Author            string   `json:"author"`
	IconURL           string   `json:"icon_url"`
	Downloads         int64    `json:"downloads"`
	DateModified      string   `json:"date_modified"`
	DisplayCategories []string `json:"display_categories"`
	Categories        []string `json:"categories"`
	ProjectType       string   `json:"project_type"`
}

type mProject struct {
	ID          string   `json:"id"`
	Slug        string   `json:"slug"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Body        string   `json:"body"`
	IconURL     string   `json:"icon_url"`
	Downloads   int64    `json:"downloads"`
	Updated     string   `json:"updated"`
	Categories  []string `json:"categories"`
	ProjectType string   `json:"project_type"`
	Loaders     []string `json:"loaders"`
	License     struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"license"`
	SourceURL  string `json:"source_url"`
	IssuesURL  string `json:"issues_url"`
	WikiURL    string `json:"wiki_url"`
	DiscordURL string `json:"discord_url"`
}

type mVersion struct {
	ID            string   `json:"id"`
	ProjectID     string   `json:"project_id"`
	Name          string   `json:"name"`
	VersionNumber string   `json:"version_number"`
	VersionType   string   `json:"version_type"`
	DatePublished string   `json:"date_published"`
	Downloads     int64    `json:"downloads"`
	GameVersions  []string `json:"game_versions"`
	Loaders       []string `json:"loaders"`
	Files         []struct {
		URL      string `json:"url"`
		Filename string `json:"filename"`
		Primary  bool   `json:"primary"`
		Size     int64  `json:"size"`
		Hashes   struct {
			SHA1   string `json:"sha1"`
			SHA512 string `json:"sha512"`
		} `json:"hashes"`
	} `json:"files"`
	Dependencies []struct {
		VersionID      string `json:"version_id"`
		ProjectID      string `json:"project_id"`
		DependencyType string `json:"dependency_type"` // required, optional, incompatible, embedded
	} `json:"dependencies"`
}

func modrinthTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t.UTC()
}

func modrinthPage(kind, slug string) string {
	if kind != "plugin" && kind != "mod" {
		kind = "project"
	}
	return "https://modrinth.com/" + kind + "/" + url.PathEscape(slug)
}

func jsonList(v []string) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// visibleCategories drops loader names, which Modrinth lists as categories.
func visibleCategories(c []string) []string {
	out := []string{}
	for _, x := range c {
		for _, k := range Categories[Modrinth] {
			if k.ID == x {
				out = append(out, x)
			}
		}
	}
	return out
}

func (c *Client) modrinthSearch(ctx context.Context, p Platform, q SearchQuery) (*SearchResult, error) {
	facets := [][]string{{"project_type:" + p.Kind}}
	var loaders []string
	for _, l := range p.Loaders {
		loaders = append(loaders, "categories:"+l)
	}
	facets = append(facets, loaders)
	if p.GameVersion != "" && !q.All {
		facets = append(facets, []string{"versions:" + p.GameVersion})
	}
	if p.Kind == "mod" {
		facets = append(facets, []string{"server_side:required", "server_side:optional"})
	}
	if q.Category != "" {
		facets = append(facets, []string{"categories:" + q.Category})
	}
	fb, _ := json.Marshal(facets)
	index := "relevance"
	switch q.Sort {
	case "downloads", "updated", "newest":
		index = q.Sort
	}
	v := url.Values{
		"query":  {q.Query},
		"facets": {string(fb)},
		"index":  {index},
		"offset": {strconv.Itoa(q.Offset)},
		"limit":  {strconv.Itoa(q.Limit)},
	}
	var res struct {
		Hits      []mHit `json:"hits"`
		TotalHits int    `json:"total_hits"`
	}
	if err := c.do(ctx, c.ModrinthURL+"/search?"+v.Encode(), nil, 5*time.Minute, &res); err != nil {
		return nil, err
	}
	out := &SearchResult{Hits: []Hit{}, Total: res.TotalHits}
	for _, h := range res.Hits {
		out.Hits = append(out.Hits, Hit{
			Source: Modrinth, ID: h.ProjectID, Slug: h.Slug, Title: h.Title, Description: h.Description, Author: h.Author,
			Icon: ImageURL(h.IconURL), Downloads: h.Downloads, Updated: modrinthTime(h.DateModified),
			Categories: visibleCategories(h.DisplayCategories), URL: modrinthPage(p.Kind, h.Slug),
		})
	}
	return out, nil
}

func (c *Client) modrinthProject(ctx context.Context, id string) (*Project, error) {
	if !ValidID(id) {
		return nil, ErrNotFound
	}
	var m mProject
	if err := c.do(ctx, c.ModrinthURL+"/project/"+url.PathEscape(id), nil, 10*time.Minute, &m); err != nil {
		return nil, err
	}
	p := &Project{
		Hit: Hit{
			Source: Modrinth, ID: m.ID, Slug: m.Slug, Title: m.Title, Description: m.Description, Icon: ImageURL(m.IconURL),
			Downloads: m.Downloads, Updated: modrinthTime(m.Updated), Categories: visibleCategories(m.Categories), URL: modrinthPage(m.ProjectType, m.Slug),
		},
		Body:    Render(m.Body),
		Links:   []Link{},
		License: cmpOr(m.License.Name, m.License.ID),
	}
	for _, l := range []Link{{"Source", m.SourceURL}, {"Issues", m.IssuesURL}, {"Wiki", m.WikiURL}, {"Discord", m.DiscordURL}} {
		if safeHref(l.URL) != "" {
			p.Links = append(p.Links, l)
		}
	}
	return p, nil
}

func (m mVersion) version(p Platform) Version {
	v := Version{
		Source: Modrinth, ProjectID: m.ProjectID, ID: m.ID, Name: m.Name, Number: m.VersionNumber, Channel: m.VersionType,
		Published: modrinthTime(m.DatePublished), Downloads: m.Downloads, GameVersions: m.GameVersions, Loaders: m.Loaders, Deps: []Dep{},
	}
	if v.GameVersions == nil {
		v.GameVersions = []string{}
	}
	if v.Loaders == nil {
		v.Loaders = []string{}
	}
	v.Compatible = p.Fits(m.Loaders) && (p.GameVersion == "" || slices.Contains(m.GameVersions, p.GameVersion))
	// the primary file, else the first jar (others are sources or javadoc)
	pick := -1
	for i, f := range m.Files {
		if f.Primary {
			pick = i
			break
		}
		if pick < 0 && strings.HasSuffix(strings.ToLower(f.Filename), ".jar") {
			pick = i
		}
	}
	if pick >= 0 {
		f := m.Files[pick]
		v.File = &File{Name: f.Filename, Size: f.Size, URL: f.URL, SHA1: f.Hashes.SHA1, SHA512: f.Hashes.SHA512}
	}
	for _, d := range m.Dependencies {
		if d.DependencyType != "required" && d.DependencyType != "optional" {
			continue // embedded or incompatible
		}
		if d.ProjectID == "" && d.VersionID == "" {
			continue
		}
		v.Deps = append(v.Deps, Dep{Source: Modrinth, ProjectID: d.ProjectID, VersionID: d.VersionID, Required: d.DependencyType == "required"})
	}
	return v
}

func (c *Client) modrinthVersions(ctx context.Context, p Platform, id string, all bool) ([]Version, error) {
	if !ValidID(id) {
		return nil, ErrNotFound
	}
	v := url.Values{"loaders": {jsonList(p.Loaders)}, "include_changelog": {"false"}}
	if p.GameVersion != "" && !all {
		v.Set("game_versions", jsonList([]string{p.GameVersion}))
	}
	var list []mVersion
	if err := c.do(ctx, c.ModrinthURL+"/project/"+url.PathEscape(id)+"/version?"+v.Encode(), nil, 5*time.Minute, &list); err != nil {
		return nil, err
	}
	out := make([]Version, 0, len(list))
	for _, m := range list {
		out = append(out, m.version(p))
	}
	return out, nil
}

func (c *Client) modrinthVersion(ctx context.Context, p Platform, id string) (*Version, error) {
	if !ValidID(id) {
		return nil, ErrNotFound
	}
	var m mVersion
	if err := c.do(ctx, c.ModrinthURL+"/version/"+url.PathEscape(id), nil, 10*time.Minute, &m); err != nil {
		return nil, err
	}
	v := m.version(p)
	return &v, nil
}

// Identify looks jars up on Modrinth by sha512: hash → version.
func (c *Client) Identify(ctx context.Context, p Platform, sha512s []string) (map[string]Version, error) {
	out := map[string]Version{}
	if len(sha512s) == 0 {
		return out, nil
	}
	hs := slices.Sorted(slices.Values(sha512s))
	var res map[string]mVersion
	if err := c.do(ctx, c.ModrinthURL+"/version_files", map[string]any{"hashes": hs, "algorithm": "sha512"}, time.Hour, &res); err != nil {
		return nil, err
	}
	for h, m := range res {
		out[strings.ToLower(h)] = m.version(p)
	}
	return out, nil
}

// Updates asks Modrinth for the newest version of each jar that fits p:
// hash → newest version.
func (c *Client) Updates(ctx context.Context, p Platform, sha512s []string) (map[string]Version, error) {
	out := map[string]Version{}
	if len(sha512s) == 0 {
		return out, nil
	}
	body := map[string]any{"hashes": slices.Sorted(slices.Values(sha512s)), "algorithm": "sha512", "loaders": p.Loaders}
	if p.GameVersion != "" {
		body["game_versions"] = []string{p.GameVersion}
	}
	var res map[string]mVersion
	if err := c.do(ctx, c.ModrinthURL+"/version_files/update", body, 10*time.Minute, &res); err != nil {
		return nil, err
	}
	for h, m := range res {
		out[strings.ToLower(h)] = m.version(p)
	}
	return out, nil
}

// Projects returns the heads of Modrinth projects by id.
func (c *Client) Projects(ctx context.Context, ids []string) (map[string]Hit, error) {
	out := map[string]Hit{}
	ids = slices.Compact(slices.Sorted(slices.Values(ids)))
	ids = slices.DeleteFunc(ids, func(s string) bool { return !ValidID(s) })
	if len(ids) == 0 {
		return out, nil
	}
	var list []mProject
	if err := c.do(ctx, c.ModrinthURL+"/projects?"+url.Values{"ids": {jsonList(ids)}}.Encode(), nil, time.Hour, &list); err != nil {
		return nil, err
	}
	for _, m := range list {
		out[m.ID] = Hit{Source: Modrinth, ID: m.ID, Slug: m.Slug, Title: m.Title, Description: m.Description, Icon: ImageURL(m.IconURL),
			Downloads: m.Downloads, Updated: modrinthTime(m.Updated), Categories: visibleCategories(m.Categories), URL: modrinthPage(m.ProjectType, m.Slug)}
	}
	return out, nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
