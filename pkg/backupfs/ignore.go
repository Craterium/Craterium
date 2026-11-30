package backupfs

import (
	"fmt"
	"path"
	"strings"
)

// Ignore is a list of paths left out of a backup, one pattern per line, a small
// subset of .gitignore:
//
//	# a comment
//	*.log              a name anywhere in the tree (no slash: matches any segment)
//	logs/              a trailing slash: folders only
//	/cache             a leading slash: only at the top of the server folder
//	plugins/dynmap/web/tiles   with a slash inside: relative to the server folder
//	world/*/region-old         * ? [..] match within one path segment
//
// Negation ("!") and "**" are not supported and rejected by ParseIgnore.
type Ignore struct {
	rules []ignoreRule
}

type ignoreRule struct {
	segs    []string // anchored: one pattern per path segment; unanchored: one pattern
	anchor  bool
	dirOnly bool
}

// MaxIgnoreLen bounds the stored pattern list.
const MaxIgnoreLen = 8 << 10

// ParseIgnore checks and compiles an ignore list.
func ParseIgnore(text string) (*Ignore, error) {
	if len(text) > MaxIgnoreLen {
		return nil, fmt.Errorf("the ignore list is longer than %d KB", MaxIgnoreLen>>10)
	}
	ig := &Ignore{}
	for n, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		bad := func(why string) error { return fmt.Errorf("line %d (%q): %s", n+1, line, why) }
		if strings.HasPrefix(line, "!") {
			return nil, bad("negation is not supported")
		}
		if strings.Contains(line, "**") {
			return nil, bad(`"**" is not supported; use a name without a slash to match anywhere`)
		}
		line = strings.ReplaceAll(line, "\\", "/")
		r := ignoreRule{dirOnly: strings.HasSuffix(line, "/"), anchor: strings.HasPrefix(line, "/")}
		line = strings.Trim(line, "/")
		if line == "" {
			return nil, bad("matches the whole server")
		}
		for seg := range strings.SplitSeq(line, "/") {
			if seg == "" || seg == "." || seg == ".." {
				return nil, bad("empty, . or .. path segments are not allowed")
			}
			if _, err := path.Match(seg, ""); err != nil {
				return nil, bad("malformed pattern")
			}
			r.segs = append(r.segs, seg)
		}
		r.anchor = r.anchor || len(r.segs) > 1
		ig.rules = append(ig.rules, r)
	}
	return ig, nil
}

// Match reports whether rel (slash separated, relative to the server folder) is
// ignored. Folders that match are skipped with everything inside them.
func (ig *Ignore) Match(rel string, dir bool) bool {
	if ig == nil {
		return false
	}
	segs := strings.Split(rel, "/")
	for _, r := range ig.rules {
		if r.dirOnly && !dir {
			continue
		}
		if r.anchor {
			if len(segs) != len(r.segs) {
				continue
			}
			ok := true
			for k := range segs {
				if m, _ := path.Match(r.segs[k], segs[k]); !m {
					ok = false
					break
				}
			}
			if ok {
				return true
			}
			continue
		}
		if m, _ := path.Match(r.segs[0], segs[len(segs)-1]); m {
			return true
		}
	}
	return false
}
