package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Craterium/Craterium/pkg/fileops"
)

// "Share log": the server's log goes to an mclo.gs-compatible service
// (config log_share.url) and the link comes back. The upload is public, so it
// needs the console right, IP addresses are removed first, and it is audited.

const (
	shareMaxBytes = 10 << 20 // mclo.gs limits
	shareMaxLines = 25000
)

var shareClient = &http.Client{Timeout: 30 * time.Second}

var (
	ipv4Re = regexp.MustCompile(`\b(?:(?:25[0-5]|2[0-4]\d|1?\d?\d)\.){3}(?:25[0-5]|2[0-4]\d|1?\d?\d)\b`)
	// IPv6 candidates; only those net.ParseIP accepts are replaced (so times
	// like 12:00:05 and ids like minecraft:stone stay)
	ipv6Re = regexp.MustCompile(`(?i)[0-9a-f]{0,4}(?::[0-9a-f]{0,4}){2,7}(?:%[0-9a-z]+)?`)
)

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

// scrubLog removes terminal colors and replaces IP addresses (players'
// addresses show in join lines).
func scrubLog(s string) string {
	s = ansiRe.ReplaceAllString(s, "")
	s = ipv4Re.ReplaceAllString(s, "**.**.**.**")
	return ipv6Re.ReplaceAllStringFunc(s, func(m string) string {
		host, _, _ := strings.Cut(m, "%")
		if ip := net.ParseIP(host); ip != nil && ip.To4() == nil {
			return "****:****"
		}
		return m
	})
}

// tailLog keeps the end of the log within the service's limits.
func tailLog(s string) (string, bool) {
	cut := false
	if len(s) > shareMaxBytes {
		s = s[len(s)-shareMaxBytes:]
		if i := strings.IndexByte(s, '\n'); i >= 0 {
			s = s[i+1:]
		}
		cut = true
	}
	if n := strings.Count(s, "\n"); n >= shareMaxLines {
		lines := strings.Split(s, "\n")
		s = strings.Join(lines[len(lines)-shareMaxLines+1:], "\n")
		cut = true
	}
	return s, cut
}

func (s *Server) shareLog(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	if s.cfg.LogShare.URL == "" {
		problem(w, http.StatusNotFound, "Log sharing is turned off on this panel (log_share.url in the config).")
		return
	}
	rt := s.runtimeFor(w, v)
	if rt == nil {
		return
	}
	// latest.log has the whole run; the console history (last 2000 lines)
	// when there is none (proxies, or a server that never started)
	var text, source string
	var f fileops.TextFile
	if err := rt.FileOp(r.Context(), v.ID, fileops.OpRead, fileops.PathParams{Path: "logs/latest.log"}, &f); err == nil && strings.TrimSpace(f.Content) != "" {
		text, source = f.Content, "logs/latest.log"
	} else {
		snap, _, cancel := rt.Subscribe(v.ID)
		cancel()
		text, source = strings.Join(snap.History, "\n"), "console"
	}
	if strings.TrimSpace(text) == "" {
		problem(w, http.StatusConflict, "The server has no log yet.")
		return
	}
	text, cut := tailLog(scrubLog(text))
	link, err := uploadLog(r.Context(), s.cfg.LogShare.URL, text)
	if err != nil {
		problem(w, http.StatusBadGateway, "The log service did not take the log: "+err.Error())
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "server.log_share", v.ID, link)
	writeJSON(w, http.StatusOK, map[string]any{"url": link, "source": source, "truncated": cut})
}

func uploadLog(ctx context.Context, api, text string) (string, error) {
	form := url.Values{"content": {text}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, api+"/1/log", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "Craterium-panel")
	resp, err := shareClient.Do(req)
	if err != nil {
		return "", errors.New("could not reach it")
	}
	defer resp.Body.Close()
	var out struct {
		Success bool   `json:"success"`
		URL     string `json:"url"`
		Error   string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out); err != nil {
		return "", fmt.Errorf("unexpected answer (%s)", resp.Status)
	}
	if !out.Success {
		if out.Error == "" {
			out.Error = resp.Status
		}
		return "", errors.New(out.Error)
	}
	if u, err := url.Parse(out.URL); err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return "", errors.New("it returned no link")
	}
	return out.URL, nil
}

// logShareHost names the service for the UI: api.mclo.gs shows as mclo.gs.
func logShareHost(api string) string {
	u, err := url.Parse(api)
	if err != nil || api == "" {
		return ""
	}
	return strings.TrimPrefix(u.Host, "api.")
}
