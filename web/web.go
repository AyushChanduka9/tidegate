// Package web embeds the built dashboard.
package web

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
)

//go:embed all:dist
var dist embed.FS

// Handler serves the dashboard. Unknown paths get index.html, because the
// dashboard routes in the browser.
func Handler() http.Handler {
	root, _ := fs.Sub(dist, "dist") // cannot fail, the directory is embedded
	files := http.FileServerFS(root)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if _, err := fs.Stat(root, strings.TrimPrefix(r.URL.Path, "/")); err != nil && r.URL.Path != "/" {
			r.URL.Path = "/"
		}
		if r.URL.Path == "/" {
			if _, err := fs.Stat(root, "index.html"); err != nil {
				http.Error(w, "this binary was built without the dashboard; run `make web` first", http.StatusNotFound)
				return
			}
		}
		files.ServeHTTP(w, r)
	})
}
