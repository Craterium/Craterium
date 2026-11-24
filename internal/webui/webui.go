// Package webui serves the SvelteKit build embedded in the binary.
// `make web` builds web/ and copies the output into dist/.
package webui

import (
	"embed"
	"html/template"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

//go:embed all:dist
var dist embed.FS

// Handler serves static files and falls back to index.html for client-side routes.
func Handler() http.Handler {
	root, _ := fs.Sub(dist, "dist")
	files := http.FileServerFS(root)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if p == "" {
			p = "index.html"
		}
		if st, err := fs.Stat(root, p); err == nil && !st.IsDir() {
			if strings.HasPrefix(p, "_app/immutable/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				w.Header().Set("Cache-Control", "no-cache")
			}
			files.ServeHTTP(w, r)
			return
		}
		// unknown file with an extension: a real 404, not the app shell
		if path.Ext(p) != "" {
			ErrorPage(w, http.StatusNotFound, "Nothing here", "This file does not exist.")
			return
		}
		index, err := fs.ReadFile(root, "index.html")
		if err != nil {
			ErrorPage(w, http.StatusServiceUnavailable, "UI not built",
				"This binary has no web UI inside. Run <code>make build</code>, or <code>make dev</code> for the dev server.")
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(index)
	})
}

var errorTmpl = template.Must(template.New("err").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex"><title>{{.Status}} · {{.Title}}</title>
<style>
:root{color-scheme:dark light;--bg:#0E1210;--s1:#151B17;--b:#2C3A2E;--t:#F1EFE6;--t2:#B9BFB4;--t3:#243026;--a:#9BD14B}
@media (prefers-color-scheme:light){:root{--bg:#F1EFE6;--s1:#E9E6DB;--b:#CFCBBC;--t:#0E1210;--t2:#3D453F;--t3:#DEDACD;--a:#4A7020}}
body{margin:0;min-height:100vh;display:grid;place-items:center;background:var(--bg);color:var(--t);font:16px/24px system-ui,sans-serif}
main{display:grid;gap:24px;justify-items:center;padding:24px}
.code{font:120px/1 ui-monospace,monospace;color:var(--t3);text-shadow:6px 6px 0 var(--s1)}
.card{max-width:440px;padding:24px;background:var(--s1);border:2px solid var(--b);border-radius:8px;box-shadow:4px 4px 0 rgba(0,0,0,.55)}
h1{margin:0 0 8px;font-size:24px}p{margin:0;color:var(--t2)}a{color:var(--a)}
code{font:13px ui-monospace,monospace;background:var(--bg);border:2px solid var(--b);border-radius:2px;padding:0 4px}
</style></head><body><main><div class="code" aria-hidden="true">{{.Status}}</div>
<div class="card"><h1>{{.Title}}</h1><p>{{.Text}}</p><p style="margin-top:16px"><a href="/">Back to the panel</a></p></div></main></body></html>`))

// ErrorPage renders a small branded HTML error page. text may contain trusted HTML.
func ErrorPage(w http.ResponseWriter, status int, title, text string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = errorTmpl.Execute(w, map[string]any{"Status": status, "Title": title, "Text": template.HTML(text)})
}
