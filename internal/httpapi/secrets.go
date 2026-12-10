package httpapi

import (
	"context"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/files"
)

// Secrets in server folders (docs/decisions.md, "Secrets in server files").
// Users without the secrets right (store.RightSecrets) do not see secret files
// at all, read config files with secret values masked, and cannot download
// folders or backups, which would hold both. files.write implies the right:
// whoever can place a plugin in the folder can read anything in it.

// SettingSecretFiles holds extra patterns an admin added, one per line.
const SettingSecretFiles = "secret_files"

// builtinSecretFiles are matched against the file name (patterns without a
// slash) or the whole path below the server folder (with one), ignoring case.
var builtinSecretFiles = []string{
	"forwarding.secret", // Velocity modern forwarding
	"*.secret",
	"*.pem", "*.key", "*.jks", "*.p12", "*.pfx", "*.keystore",
	".env", "*.env",
	"credentials.json", "secrets.yml", "secrets.yaml", "secret.yml", "secret.yaml",
	"plugins/discordsrv/config.yml", // the bot token sits at the top
}

// maxSecretPatterns bounds the admin's list (each one is matched against every path listed).
const maxSecretPatterns = 100

// secretPatterns returns the built-in patterns plus the admin's.
func (s *Server) secretPatterns(ctx context.Context) []string {
	out := slices.Clone(builtinSecretFiles)
	if kv, err := s.store.Settings(ctx); err == nil {
		out = append(out, parseSecretPatterns(kv[SettingSecretFiles])...)
	}
	return out
}

// parseSecretPatterns reads the admin's list: one pattern per line, blank
// lines and lines starting with # ignored, invalid patterns dropped.
func parseSecretPatterns(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		l = strings.ToLower(strings.TrimSpace(l))
		if l == "" || strings.HasPrefix(l, "#") || validSecretPattern(l) != "" {
			continue
		}
		out = append(out, strings.Trim(l, "/"))
		if len(out) == maxSecretPatterns {
			break
		}
	}
	return out
}

// validSecretPattern returns "" or why p cannot be used.
func validSecretPattern(p string) string {
	if len(p) > 200 {
		return "A pattern has at most 200 characters."
	}
	if strings.Contains(p, "..") {
		return "A pattern cannot contain \"..\"."
	}
	if _, err := path.Match(p, ""); err != nil {
		return "\"" + p + "\" is not a valid pattern (use * and ? as wildcards)."
	}
	return ""
}

// isSecretFile reports whether p (a path below the server folder) matches one of patterns.
func isSecretFile(p string, patterns []string) bool {
	c, err := files.Clean(p)
	if err != nil || c == "." {
		return false
	}
	c = strings.ToLower(c)
	base := path.Base(c)
	for _, pat := range patterns {
		target := base
		if strings.Contains(pat, "/") {
			target = c
		}
		if ok, _ := path.Match(pat, target); ok {
			return true
		}
	}
	return false
}

// canSecrets reports whether the signed-in user sees secrets on v.
func (s *Server) canSecrets(r *http.Request, v *store.Server) bool {
	return s.can(r, v, store.RightSecrets)
}

// ---- masking values in text files ----

const secretMask = "********"

// textExts are the files whose values are masked; others are sent as they
// are (a binary file has no lines to mask).
var textExts = map[string]bool{
	".properties": true, ".yml": true, ".yaml": true, ".toml": true, ".json": true, ".json5": true,
	".conf": true, ".cfg": true, ".ini": true, ".txt": true, ".hocon": true, ".xml": false,
}

// maskable reports whether p is a text file whose secret values are masked.
func maskable(p string) bool {
	return textExts[strings.ToLower(path.Ext(p))]
}

var (
	// key: value, key = value, "key": "value", - key: value
	keyValue = regexp.MustCompile(`^(\s*(?:-\s+)?["']?)([A-Za-z0-9_.\-]+)(["']?\s*[:=]\s*)(.*?)(,?)\s*$`)
	// user:password@ in URLs (JDBC, MongoDB, Redis, webhooks)
	urlCreds = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.\-]*://[^\s:/@"']+:)([^\s@/"']+)(@)`)
)

// secretWords are the words (or two adjacent words joined) in a key that
// name a secret. Whole words only: "bypass" or "compass" are not "pass".
var secretWords = map[string]bool{
	"password": true, "passwd": true, "pass": true, "pwd": true, "passphrase": true,
	"secret": true, "token": true, "credential": true, "credentials": true, "webhook": true,
	"apikey": true, "privatekey": true, "accesskey": true, "secretkey": true, "licensekey": true,
	"authkey": true, "connectionstring": true, "jdbcurl": true, "dsn": true,
}

// keyWords splits a key into lower-case words: dbPassword, db-password,
// DB_PASSWORD, mySQLPassword (my sql password).
func keyWords(k string) []string {
	var words []string
	var cur []rune
	rs := []rune(k)
	flush := func() {
		if len(cur) > 0 {
			words = append(words, strings.ToLower(string(cur)))
			cur = nil
		}
	}
	for i, c := range rs {
		switch {
		case !unicode.IsLetter(c) && !unicode.IsDigit(c):
			flush()
			continue
		case unicode.IsUpper(c) && len(cur) > 0:
			prevLower := unicode.IsLower(cur[len(cur)-1]) || unicode.IsDigit(cur[len(cur)-1])
			nextLower := i+1 < len(rs) && unicode.IsLower(rs[i+1])
			// aB starts a word; in ABc the B starts one (SQLPassword)
			if prevLower || nextLower {
				flush()
			}
		}
		cur = append(cur, c)
	}
	flush()
	return words
}

// secretKeyName reports whether a config key names a secret value.
func secretKeyName(k string) bool {
	words := keyWords(k)
	for i, w := range words {
		if secretWords[w] || i > 0 && secretWords[words[i-1]+w] {
			return true
		}
	}
	return false
}

// maskSecrets replaces the values of secret keys and passwords in URLs with
// ********. It works line by line, which covers properties, YAML, TOML and
// pretty-printed JSON; a value spread over several lines (a YAML block) is not
// masked. It reports whether anything was masked.
func maskSecrets(text string) (string, bool) {
	lines := strings.Split(text, "\n")
	masked := false
	for i, l := range lines {
		cr := strings.HasSuffix(l, "\r")
		l = strings.TrimSuffix(l, "\r")
		out := l
		if m := keyValue.FindStringSubmatch(l); m != nil && !strings.HasPrefix(strings.TrimSpace(m[1]), "#") && secretKeyName(m[2]) {
			if v := strings.TrimSpace(m[4]); maskableValue(v) {
				out = m[1] + m[2] + m[3] + quoteLike(v, secretMask) + m[5]
			}
		}
		if u := urlCreds.ReplaceAllString(out, "${1}"+secretMask+"${3}"); u != out {
			out = u
		}
		if out != l {
			masked = true
		}
		if cr {
			out += "\r"
		}
		lines[i] = out
	}
	return strings.Join(lines, "\n"), masked
}

// maskableValue: there is something to hide, and it is not the start of a
// block, a boolean or an empty string.
func maskableValue(v string) bool {
	switch strings.ToLower(strings.Trim(v, `"'`)) {
	case "", "true", "false", "null", "~", "none", "|", ">", "|-", ">-":
		return false
	}
	return !strings.HasPrefix(v, "{") && !strings.HasPrefix(v, "[") && !strings.HasPrefix(v, "#")
}

// quoteLike keeps v's quotes around the mask, so the file still parses.
func quoteLike(v, mask string) string {
	for _, q := range []string{`"`, `'`} {
		if len(v) >= 2 && strings.HasPrefix(v, q) && strings.HasSuffix(v, q) {
			return q + mask + q
		}
	}
	return mask
}

// ---- admin API: extra secret file patterns ----

type secretFilesView struct {
	Patterns string   `json:"patterns"` // the admin's list, as typed
	Builtin  []string `json:"builtin"`
}

func (s *Server) getSecretFiles(w http.ResponseWriter, r *http.Request) {
	kv, err := s.store.Settings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, secretFilesView{Patterns: kv[SettingSecretFiles], Builtin: builtinSecretFiles})
}

func (s *Server) putSecretFiles(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Patterns string `json:"patterns"`
	}
	if !decode(w, r, &in) {
		return
	}
	n := 0
	for _, l := range strings.Split(in.Patterns, "\n") {
		l = strings.ToLower(strings.TrimSpace(l))
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		if msg := validSecretPattern(l); msg != "" {
			problem(w, http.StatusUnprocessableEntity, msg)
			return
		}
		if n++; n > maxSecretPatterns {
			problem(w, http.StatusUnprocessableEntity, "At most 100 patterns.")
			return
		}
	}
	if err := s.store.SetSettings(r.Context(), map[string]string{SettingSecretFiles: strings.TrimSpace(in.Patterns)}); err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "settings.secret_files", "", "")
	s.getSecretFiles(w, r)
}
