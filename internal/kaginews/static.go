package kaginews

import (
	"embed"
	"io/fs"
	"mime"
	"net/http"
	"path/filepath"
	"strings"
)

//go:embed web
var webFS embed.FS

// handleStatic serves the embedded PWA files from memory. Files are written
// directly instead of going through http.FileServer, whose path
// canonicalization redirects /index.html to ./ and causes a redirect loop.
func handleStatic(w http.ResponseWriter, r *http.Request) {
	sub, err := fs.Sub(webFS, "web")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	p := r.URL.Path
	switch {
	case p == "/":
		p = "/index.html"
	case p == "/manifest.json" || p == "/sw.js":
		// served as-is from web/
	case strings.HasPrefix(p, "/static/"):
		p = "/" + strings.TrimPrefix(p, "/static/")
	default:
		http.NotFound(w, r)
		return
	}
	data, err := fs.ReadFile(sub, strings.TrimPrefix(p, "/"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if ct := mime.TypeByExtension(filepath.Ext(p)); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(data)
}
