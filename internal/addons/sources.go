package addons

import (
	"context"
	"net/http"
	"strings"
)

var errSource = &Error{Status: http.StatusBadRequest, Message: "This server cannot use that source."}

// Search finds projects on source that fit p.
func (c *Client) Search(ctx context.Context, p Platform, source string, q SearchQuery) (*SearchResult, error) {
	if !p.Has(source) {
		return nil, errSource
	}
	q.Query = strings.TrimSpace(q.Query)
	if len(q.Query) > 200 {
		q.Query = q.Query[:200]
	}
	q.Limit = max(1, min(q.Limit, 50))
	q.Offset = max(0, min(q.Offset, 10000))
	if q.Category != "" && !knownCategory(source, q.Category) {
		q.Category = ""
	}
	if source == Hangar {
		return c.hangarSearch(ctx, p, q)
	}
	return c.modrinthSearch(ctx, p, q)
}

func knownCategory(source, id string) bool {
	for _, c := range Categories[source] {
		if c.ID == id {
			return true
		}
	}
	return false
}

// Project returns a project page.
func (c *Client) Project(ctx context.Context, p Platform, source, id string) (*Project, error) {
	if !p.Has(source) {
		return nil, errSource
	}
	if source == Hangar {
		return c.hangarProject(ctx, id)
	}
	return c.modrinthProject(ctx, id)
}

// Versions lists a project's versions for p's loaders, newest first; only
// those for p's Minecraft version unless all is set.
func (c *Client) Versions(ctx context.Context, p Platform, source, id string, all bool) ([]Version, error) {
	if !p.Has(source) {
		return nil, errSource
	}
	if source == Hangar {
		return c.hangarVersions(ctx, p, id, all)
	}
	return c.modrinthVersions(ctx, p, id, all)
}

// Version returns one version of a project.
func (c *Client) Version(ctx context.Context, p Platform, source, project, id string) (*Version, error) {
	if !p.Has(source) {
		return nil, errSource
	}
	var v *Version
	var err error
	if source == Hangar {
		v, err = c.hangarVersion(ctx, p, project, id)
	} else {
		v, err = c.modrinthVersion(ctx, p, id)
	}
	if err != nil {
		return nil, err
	}
	if source == Modrinth && v.ProjectID != project {
		return nil, ErrNotFound // a version of another project
	}
	return v, nil
}

// Latest picks the version to install: the newest compatible release, else
// the newest compatible one. nil when nothing fits.
func Latest(list []Version) *Version {
	var pick *Version
	for i := range list {
		v := &list[i]
		if !v.Compatible || v.File == nil || v.File.External != "" {
			continue
		}
		if isRelease(v.Channel) {
			return v
		}
		if pick == nil {
			pick = v
		}
	}
	return pick
}

// channelRank orders release channels: 0 release, 1 beta (and unknown
// Hangar channels), 2 alpha, snapshot and dev builds.
func channelRank(channel string) int {
	switch c := strings.ToLower(channel); {
	case c == "" || isRelease(c):
		return 0
	case c == "alpha" || c == "snapshot" || c == "snapshots" || c == "dev" || c == "nightly":
		return 2
	default:
		return 1
	}
}

// UpdateAllowed reports whether a version on channel may be offered as an
// update of an installed version on installed (Modrinth version_type or a
// Hangar channel; "" = unknown, treated as a release): releases for a
// release, betas too for a beta, anything for an alpha, or anything when
// prerelease is on.
func UpdateAllowed(installed, channel string, prerelease bool) bool {
	return prerelease || channelRank(channel) <= channelRank(installed)
}

// LatestUpdate picks the newest compatible version in list (newest first)
// that UpdateAllowed for the installed channel; nil when none.
func LatestUpdate(list []Version, installed string, prerelease bool) *Version {
	for i := range list {
		v := &list[i]
		if v.Compatible && v.File != nil && v.File.External == "" && UpdateAllowed(installed, v.Channel, prerelease) {
			return v
		}
	}
	return nil
}

func isRelease(channel string) bool {
	c := strings.ToLower(channel)
	return c == "release" || c == "releases" || c == "stable"
}

// Resolved is a dependency with the project and version that would be installed.
type Resolved struct {
	Source    string `json:"source"`
	ProjectID string `json:"project_id"`
	Title     string `json:"title"`
	Icon      string `json:"icon"`
	VersionID string `json:"version_id,omitempty"`
	Version   string `json:"version,omitempty"`
	// Problem: why it cannot be installed from here (hosted elsewhere, no
	// version for this server). External links to it then.
	Problem  string `json:"problem,omitempty"`
	External string `json:"external,omitempty"`
}

// Resolve finds what to install for a dependency.
func (c *Client) Resolve(ctx context.Context, p Platform, d Dep) Resolved {
	r := Resolved{Source: d.Source, ProjectID: d.ProjectID, Title: d.Name}
	if d.External != "" {
		r.Problem, r.External = "Hosted outside Hangar; install it yourself.", safeHref(d.External)
		return r
	}
	switch d.Source {
	case Modrinth:
		if d.ProjectID == "" && d.VersionID != "" {
			v, err := c.modrinthVersion(ctx, p, d.VersionID)
			if err != nil {
				r.Problem = "Not found on Modrinth."
				return r
			}
			r.ProjectID = v.ProjectID
		}
		if heads, err := c.Projects(ctx, []string{r.ProjectID}); err == nil {
			if h, ok := heads[r.ProjectID]; ok {
				r.Title, r.Icon, r.External = h.Title, h.Icon, h.URL
			}
		}
		if r.Title == "" {
			r.Title = r.ProjectID
		}
		var v *Version
		if d.VersionID != "" {
			if x, err := c.modrinthVersion(ctx, p, d.VersionID); err == nil && x.Compatible {
				v = x
			}
		}
		if v == nil {
			list, err := c.modrinthVersions(ctx, p, r.ProjectID, false)
			if err != nil {
				r.Problem = "Could not look it up on Modrinth."
				return r
			}
			v = Latest(list)
		}
		if v == nil {
			r.Problem = "No version for this server."
			return r
		}
		r.VersionID, r.Version = v.ID, v.Number
	case Hangar:
		if d.ProjectID == "" {
			r.Problem = "Not found on Hangar."
			return r
		}
		h, err := c.hangarProjectHead(ctx, d.ProjectID)
		if err != nil {
			r.Problem = "Not found on Hangar."
			return r
		}
		hit := h.hit()
		r.ProjectID, r.Title, r.Icon, r.External = hit.ID, hit.Title, hit.Icon, hit.URL
		list, err := c.hangarVersions(ctx, p, hit.ID, false)
		if err != nil {
			r.Problem = "Could not look it up on Hangar."
			return r
		}
		v := Latest(list)
		if v == nil {
			r.Problem = "No version for this server."
			return r
		}
		r.VersionID, r.Version = v.ID, v.Number
	}
	return r
}
