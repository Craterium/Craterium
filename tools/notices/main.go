// Command notices writes THIRD_PARTY_NOTICES.txt: the license texts of everything that ships in a
// Craterium binary or image (Go modules, the Go runtime, the npm packages bundled into the web UI,
// fonts and icons). It also checks that each of those licenses can be combined with Craterium's
// AGPL-3.0 and fails on anything it does not recognise, so a new dependency is looked at by a human.
//
//	go run ./tools/notices                    # regenerate (needs web/node_modules: cd web && npm ci)
//	go run ./tools/notices -check             # fail if the committed file is stale or a license is not allowed (CI)
//	go run ./tools/notices -bundle <dir>      # also fail if a source map in <dir> names an npm package
//	                                          # that is missing from the notices (see -bundle below)
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

const out = "THIRD_PARTY_NOTICES.txt"

// platforms are every target that release binaries or images are built for; deps can differ per platform.
var platforms = []string{"linux/amd64", "linux/arm64", "windows/amd64", "darwin/arm64"}

// clientRuntime are devDependencies whose runtime code the compiler inlines into the browser bundle.
// Everything in package.json "dependencies" (and what they pull in) is added on top. Verify with
// -bundle against a source-mapped build after upgrading SvelteKit or adding a dependency.
var clientRuntime = []string{"svelte", "@sveltejs/kit", "devalue", "clsx"}

// assets are files in the web UI that are not npm packages.
var assets = []component{
	{name: "SUSE font (web/static/fonts)", dir: "web/static/fonts", files: []string{"SUSE-OFL.txt"}},
	{name: "Fragment Mono font (web/static/fonts)", dir: "web/static/fonts", files: []string{"FragmentMono-OFL.txt"}},
	{name: "Monocraft font (web/static/fonts)", dir: "web/static/fonts", files: []string{"Monocraft-OFL.txt"}},
	{name: "Craterium Icons (web/icons)", dir: "web/icons", files: []string{"LICENSE"}},
}

// allowed are the licenses that may be combined with AGPL-3.0, and why.
var allowed = map[string]string{
	"MIT":           "permissive",
	"BSD-2-Clause":  "permissive",
	"BSD-3-Clause":  "permissive",
	"ISC":           "permissive",
	"0BSD":          "permissive",
	"Apache-2.0":    "GPLv3-compatible (FSF), and AGPL-3.0 section 13 allows combining with GPLv3",
	"MPL-2.0":       "GPL-compatible through MPL-2.0 section 3.3 (secondary licenses)",
	"Unlicense":     "public domain dedication",
	"CC0-1.0":       "public domain dedication",
	"public-domain": "public domain (SQLite)",
	"Go-PATENTS":    "Google's additional patent grant for Go, not a restriction",
	"OFL-1.1":       "fonts: shipped as separate files next to the code (aggregation), not combined with it",
	"CC-BY-4.0":     "data and icons: attribution only, GPLv3-compatible (FSF)",
	"CC-BY-SA-4.0":  "icons: one-way compatible with GPLv3 (Creative Commons); Craterium Icons add a permission for unmodified use",
}

// fingerprints identify a license by phrases from its text (lowercased, whitespace collapsed).
// A file can match several (aggregated third-party files list many licenses).
var fingerprints = []struct {
	id  string
	all []string
	not []string
}{
	{id: "Apache-2.0", all: []string{"apache license", "version 2.0"}},
	{id: "MIT", all: []string{"permission is hereby granted, free of charge, to any person obtaining a copy"}, not: []string{"sil open font license"}},
	{id: "BSD-3-Clause", all: []string{"redistribution and use in source and binary forms", "endorse or promote products derived from this software"}},
	{id: "BSD-2-Clause", all: []string{"redistribution and use in source and binary forms"}, not: []string{"endorse or promote products derived from this software"}},
	{id: "ISC", all: []string{"permission to use, copy, modify, and", "distribute this software for any purpose with or without fee is hereby granted"}},
	{id: "MPL-2.0", all: []string{"mozilla public license", "2.0"}},
	{id: "Unlicense", all: []string{"this is free and unencumbered software released into the public domain"}},
	{id: "CC0-1.0", all: []string{"cc0 1.0 universal"}},
	{id: "public-domain", all: []string{"dedicated to the public domain"}, not: []string{"creative commons"}},
	{id: "public-domain", all: []string{"the author disclaims copyright to this source code"}},
	{id: "Go-PATENTS", all: []string{"additional ip rights grant (patents)"}},
	{id: "OFL-1.1", all: []string{"sil open font license", "version 1.1"}},
	{id: "CC-BY-SA-4.0", all: []string{"attribution-sharealike 4.0 international"}},
	{id: "CC-BY-4.0", all: []string{"creative commons attribution 4.0 international"}},
	// known incompatible or needing a human: never in allowed, so they fail with a clear name
	{id: "GPL/LGPL/AGPL (check version)", all: []string{"gnu general public license"}},
	{id: "GPL/LGPL/AGPL (check version)", all: []string{"gnu lesser general public license"}},
	{id: "GPL/LGPL/AGPL (check version)", all: []string{"gnu affero general public license"}},
	{id: "EPL", all: []string{"eclipse public license"}},
	{id: "CDDL", all: []string{"common development and distribution license"}},
	{id: "SSPL", all: []string{"server side public license"}},
	{id: "BUSL", all: []string{"business source license"}},
	{id: "Commons-Clause", all: []string{"commons clause"}},
	{id: "JSON (good, not evil)", all: []string{"shall be used for good, not evil"}},
	{id: "NonCommercial", all: []string{"noncommercial"}},
}

// notApplicable are license files of material that is not compiled into anything we ship; their text
// stays in the notices but is not classified.
var notApplicable = map[string]string{
	"modernc.org/memory/LICENSE-LOGO": "points at the source of the repository's logo image, which is not part of the Go package",
}

// noticeOnly are files that accompany a license but carry none themselves.
var noticeOnly = regexp.MustCompile(`(?i)^(notice|patents|copyright)([-._].*)?$`)

var licenseFile = regexp.MustCompile(`(?i)^(licen[cs]e|copying|notice|patents|copyright|thirdpartynotices)([-._].*)?$`)

type component struct {
	name    string
	dir     string
	files   []string // explicit files; empty means "scan dir"
	spdx    string   // declared license (npm package.json); empty means "detect from the text"
	license []string // resolved, for the summary
}

func main() {
	check := flag.Bool("check", false, "exit 1 if "+out+" is out of date")
	bundle := flag.String("bundle", "", "directory of a source-mapped web build (web/.svelte-kit/output/client); "+
		"fail if it contains an npm package that is not in the notices")
	flag.Parse()
	text, npm, err := generate()
	if err != nil {
		fail(err)
	}
	if *bundle != "" {
		if err := checkBundle(*bundle, npm); err != nil {
			fail(err)
		}
	}
	if *check {
		cur, _ := os.ReadFile(out)
		if !bytes.Equal(cur, text) {
			fail(errors.New(out + " is out of date; run: make notices"))
		}
		return
	}
	if err := os.WriteFile(out, text, 0o644); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "notices:", err)
	os.Exit(1)
}

func goCmd(env []string, args ...string) (string, error) {
	cmd := exec.Command("go", args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stderr = os.Stderr
	b, err := cmd.Output()
	return strings.TrimSpace(string(b)), err
}

func goModules() ([]component, error) {
	seen := map[string]bool{}
	var comps []component
	for _, pl := range platforms {
		goos, goarch, _ := strings.Cut(pl, "/")
		list, err := goCmd([]string{"CGO_ENABLED=0", "GOOS=" + goos, "GOARCH=" + goarch}, "list", "-deps", "-f",
			"{{if and .Module (not .Module.Main)}}{{.Module.Path}}@{{.Module.Version}}\t{{.Module.Dir}}{{end}}", "./cmd/craterium")
		if err != nil {
			return nil, fmt.Errorf("go list (%s): %w", pl, err)
		}
		for line := range strings.SplitSeq(list, "\n") {
			name, dir, ok := strings.Cut(line, "\t")
			if !ok || seen[name] {
				continue
			}
			seen[name] = true
			comps = append(comps, component{name: name, dir: dir})
		}
	}
	sort.Slice(comps, func(i, j int) bool { return comps[i].name < comps[j].name })
	goroot, err := goCmd(nil, "env", "GOROOT")
	if err != nil {
		return nil, err
	}
	return append([]component{{name: "Go standard library and runtime", dir: goroot, files: []string{"LICENSE", "PATENTS"}}}, comps...), nil
}

type lockPkg struct {
	Version      string            `json:"version"`
	License      string            `json:"license"`
	Dev          bool              `json:"dev"`
	Dependencies map[string]string `json:"dependencies"`
}

// npmPackages are package.json "dependencies" with their production closure from package-lock.json,
// plus clientRuntime. Type-only packages (@types/*) ship no code and are left out.
func npmPackages() ([]component, error) {
	var pj struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	var lock struct {
		Packages map[string]lockPkg `json:"packages"`
	}
	if err := readJSON("web/package.json", &pj); err != nil {
		return nil, err
	}
	if err := readJSON("web/package-lock.json", &lock); err != nil {
		return nil, err
	}
	queue := slices.Sorted(func(yield func(string) bool) {
		for k := range pj.Dependencies {
			if !yield(k) {
				return
			}
		}
	})
	queue = append(queue, clientRuntime...)
	seen := map[string]bool{}
	var comps []component
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if seen[name] || strings.HasPrefix(name, "@types/") {
			continue
		}
		seen[name] = true
		key := "node_modules/" + name
		p, ok := lock.Packages[key]
		if !ok {
			return nil, fmt.Errorf("npm: %s is not in web/package-lock.json", name)
		}
		if _, err := os.Stat(filepath.Join("web", key)); err != nil {
			return nil, fmt.Errorf("npm: %s is not installed; run: cd web && npm ci", name)
		}
		comps = append(comps, component{name: name + "@" + p.Version, dir: filepath.Join("web", key), spdx: p.License})
		// devDependencies of clientRuntime packages are compiler-side; only follow production edges
		if !p.Dev {
			for dep := range p.Dependencies {
				queue = append(queue, dep)
			}
		}
	}
	sort.Slice(comps, func(i, j int) bool { return comps[i].name < comps[j].name })
	return comps, nil
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func generate() ([]byte, []component, error) {
	goComps, err := goModules()
	if err != nil {
		return nil, nil, err
	}
	npm, err := npmPackages()
	if err != nil {
		return nil, nil, err
	}
	sections := []struct {
		title string
		comps []component
	}{
		{"Go modules compiled into the craterium binary", goComps},
		{"npm packages bundled into the web UI (embedded in the binary)", npm},
		{"Fonts and icons in the web UI", slices.Clone(assets)},
	}

	var problems []string
	var body bytes.Buffer
	for si := range sections {
		s := &sections[si]
		fmt.Fprintf(&body, "\n%s\n%s\n%s\n", strings.Repeat("#", 78), s.title, strings.Repeat("#", 78))
		for ci := range s.comps {
			c := &s.comps[ci]
			texts, err := licenseTexts(c)
			if err != nil {
				return nil, nil, err
			}
			ids, bad := classify(c, texts)
			c.license = ids
			if bad != "" {
				problems = append(problems, fmt.Sprintf("%s: %s", c.name, bad))
			}
			fmt.Fprintf(&body, "\n%s\n%s (%s)\n", strings.Repeat("=", 78), c.name, strings.Join(ids, ", "))
			for _, t := range texts {
				fmt.Fprintf(&body, "%s\n--- %s ---\n\n%s\n", strings.Repeat("-", 78), t.file, t.text)
			}
		}
	}
	if len(problems) > 0 {
		return nil, nil, fmt.Errorf("licenses not allowed with AGPL-3.0 or not recognised (add them to allowed/fingerprints in tools/notices only after checking):\n  %s",
			strings.Join(problems, "\n  "))
	}

	var b bytes.Buffer
	b.WriteString("Third-party notices for Craterium\n\n")
	b.WriteString("Craterium is licensed under the GNU Affero General Public License v3.0 (see LICENSE).\n")
	b.WriteString("Binaries and container images also contain the following third-party software,\n")
	b.WriteString("each under the license reproduced below.\n")
	b.WriteString("Generated by tools/notices; do not edit by hand (run: make notices).\n\n")
	b.WriteString("Summary\n")
	for _, s := range sections {
		fmt.Fprintf(&b, "\n  %s:\n", s.title)
		for _, c := range s.comps {
			fmt.Fprintf(&b, "    %-64s %s\n", c.name, strings.Join(c.license, ", "))
		}
	}
	b.Write(body.Bytes())
	return b.Bytes(), npm, nil
}

type licenseText struct{ file, text string }

func licenseTexts(c *component) ([]licenseText, error) {
	files := c.files
	if len(files) == 0 {
		entries, err := os.ReadDir(c.dir)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", c.name, err)
		}
		for _, e := range entries {
			if !e.IsDir() && licenseFile.MatchString(e.Name()) {
				files = append(files, e.Name())
			}
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("%s: no license file found in %s", c.name, c.dir)
	}
	sort.Strings(files)
	var texts []licenseText
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(c.dir, f))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", c.name, err)
		}
		texts = append(texts, licenseText{f, normalize(data)})
	}
	return texts, nil
}

// classify returns the licenses of a component and, if any of them is not allowed, why.
// npm packages use their declared SPDX expression, and every license found in their texts (bundled
// third-party notices included) must be allowed too; everything else is detected from the text.
func classify(c *component, texts []licenseText) ([]string, string) {
	if c.spdx != "" {
		ids, bad := spdxCheck(c.spdx)
		for _, t := range texts {
			for _, id := range detect(t.text) {
				if _, ok := allowed[id]; !ok && bad == "" {
					bad = t.file + ": " + id + " is not on the allow list"
				}
			}
		}
		return ids, bad
	}
	found := map[string]bool{}
	module, _, _ := strings.Cut(c.name, "@")
	for _, t := range texts {
		if _, ok := notApplicable[module+"/"+t.file]; ok {
			continue
		}
		ids := detect(t.text)
		if len(ids) == 0 && !noticeOnly.MatchString(t.file) {
			return []string{"unknown"}, t.file + ": license not recognised"
		}
		for _, id := range ids {
			found[id] = true
		}
	}
	ids := slices.Sorted(func(yield func(string) bool) {
		for id := range found {
			if !yield(id) {
				return
			}
		}
	})
	if len(ids) == 0 {
		return []string{"unknown"}, "no license recognised"
	}
	for _, id := range ids {
		if _, ok := allowed[id]; !ok {
			return ids, id + " is not on the allow list"
		}
	}
	return ids, ""
}

var space = regexp.MustCompile(`[\s*#>|]+`)

// mplSecondary is MPL-2.0's definition of "Secondary License", which names the GNU licenses
// without putting anything under them.
var mplSecondary = regexp.MustCompile(`"secondary license" means either the gnu general public license.*?any later versions of those licenses`)

func detect(text string) []string {
	t := space.ReplaceAllString(strings.ToLower(text), " ")
	t = mplSecondary.ReplaceAllString(t, "")
	var ids []string
	for _, f := range fingerprints {
		if slices.Contains(ids, f.id) {
			continue
		}
		match := true
		for _, s := range f.all {
			match = match && strings.Contains(t, s)
		}
		for _, s := range f.not {
			match = match && !strings.Contains(t, s)
		}
		if match {
			ids = append(ids, f.id)
		}
	}
	return ids
}

// spdxCheck handles the expressions npm packages use: "MIT", "(MPL-2.0 OR Apache-2.0)", "A AND B".
// An OR is fine if one side is allowed (that side is the one we use).
func spdxCheck(expr string) ([]string, string) {
	e := strings.TrimSpace(strings.Trim(strings.TrimSpace(expr), "()"))
	if strings.ContainsAny(e, "()") {
		return []string{expr}, "SPDX expression too complex to check automatically"
	}
	if alts := strings.Split(e, " OR "); len(alts) > 1 {
		for _, a := range alts {
			if _, ok := allowed[strings.TrimSpace(a)]; ok {
				return []string{expr + " (used under " + strings.TrimSpace(a) + ")"}, ""
			}
		}
		return []string{expr}, "no allowed alternative in " + expr
	}
	for _, a := range strings.Split(e, " AND ") {
		if _, ok := allowed[strings.TrimSpace(a)]; !ok {
			return []string{expr}, strings.TrimSpace(a) + " is not on the allow list"
		}
	}
	return []string{expr}, ""
}

// checkBundle reads every source map under dir and fails if a source comes from an npm package that
// the notices do not list. Build one with: cd web && npx vite build --sourcemap true
func checkBundle(dir string, npm []component) error {
	listed := map[string]bool{}
	for _, c := range npm {
		listed[c.name[:strings.LastIndex(c.name, "@")]] = true
	}
	pkg := regexp.MustCompile(`node_modules/((?:@[^/]+/)?[^/]+)/`)
	found := map[string]bool{}
	maps := 0
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".map") {
			return err
		}
		var m struct {
			Sources []string `json:"sources"`
		}
		if err := readJSON(path, &m); err != nil {
			return err
		}
		maps++
		for _, s := range m.Sources {
			// the last node_modules segment is the package the code belongs to
			if all := pkg.FindAllStringSubmatch(s, -1); len(all) > 0 {
				found[all[len(all)-1][1]] = true
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if maps == 0 {
		return fmt.Errorf("no source maps in %s; build with: cd web && npx vite build --sourcemap true", dir)
	}
	var missing []string
	for p := range found {
		if !listed[p] {
			missing = append(missing, p)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("npm packages in the web bundle but not in the notices (add them to clientRuntime in tools/notices): %s",
			strings.Join(missing, ", "))
	}
	return nil
}

// normalize makes output identical on Windows and Linux checkouts.
func normalize(b []byte) string {
	return strings.TrimRight(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
}
