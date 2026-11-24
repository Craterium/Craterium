package httpapi

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Craterium/Craterium/internal/config"
	"github.com/Craterium/Craterium/internal/store"
)

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	e, err := s.settings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"instance_name":         e.InstanceName,
		"public_url":            e.PublicURL,
		"craterium_api_url":     e.CrateriumAPI,
		"default_craterium_api": config.DefaultCrateriumAPI,
		"locked":                e.Locked,
		"onboarding_done":       e.OnboardingDone,
	})
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		InstanceName    *string `json:"instance_name"`
		PublicURL       *string `json:"public_url"`
		CrateriumAPIURL *string `json:"craterium_api_url"`
	}
	if !decode(w, r, &in) {
		return
	}
	kv := map[string]string{}
	if in.InstanceName != nil {
		v := strings.TrimSpace(*in.InstanceName)
		if v == "" || utf8.RuneCountInString(v) > 48 {
			problem(w, http.StatusUnprocessableEntity, "Panel name must be 1 to 48 characters.")
			return
		}
		kv[store.SettingInstanceName] = v
	}
	if in.PublicURL != nil {
		if s.cfg.Server.PublicURL != "" {
			problem(w, http.StatusConflict, "The panel URL is set in the config file (server.public_url) and cannot be changed here.")
			return
		}
		v := strings.TrimRight(strings.TrimSpace(*in.PublicURL), "/")
		if err := config.CheckHTTPURL(v); err != nil {
			problem(w, http.StatusUnprocessableEntity, "Panel URL: "+err.Error()+".")
			return
		}
		kv[store.SettingPublicURL] = v
	}
	if in.CrateriumAPIURL != nil {
		v := strings.TrimRight(strings.TrimSpace(*in.CrateriumAPIURL), "/")
		if err := config.CheckHTTPURL(v); err != nil {
			problem(w, http.StatusUnprocessableEntity, "Craterium API URL: "+err.Error()+".")
			return
		}
		kv[store.SettingCrateriumAPI] = v
	}
	if err := s.store.SetSettings(r.Context(), kv); err != nil {
		s.internal(w, r, err)
		return
	}
	keys := make([]string, 0, len(kv))
	for k := range kv {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	s.store.Audit(r.Context(), userFrom(r).ID, "settings.updated", "", strings.Join(keys, ","))
	s.getSettings(w, r)
}

// testCrateriumAPI checks a URL before the admin saves it, and shows what it offers.
func (s *Server) testCrateriumAPI(w http.ResponseWriter, r *http.Request) {
	var in struct {
		URL string `json:"url"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.URL = strings.TrimRight(strings.TrimSpace(in.URL), "/")
	if err := config.CheckHTTPURL(in.URL); err != nil {
		problem(w, http.StatusUnprocessableEntity, "URL: "+err.Error()+".")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	start := time.Now()
	inst, list, err := s.api.Probe(ctx, in.URL)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	names := make([]map[string]any, 0, len(list))
	for _, sw := range list {
		names = append(names, map[string]any{"id": sw.ID, "name": sw.Name, "category": sw.Category, "downloadable": sw.DownloadsAvailable})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"version":    inst.Version,
		"latency_ms": time.Since(start).Milliseconds(),
		"software":   names,
	})
}

// software lists server software from the configured Craterium API.
func (s *Server) software(w http.ResponseWriter, r *http.Request) {
	e, err := s.settings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	list, err := s.api.Software(ctx, e.CrateriumAPI)
	if err != nil {
		problem(w, http.StatusBadGateway, "The Craterium API at "+e.CrateriumAPI+" is not reachable: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"source": e.CrateriumAPI, "items": list})
}
