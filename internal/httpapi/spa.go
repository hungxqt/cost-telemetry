package httpapi

import (
	"errors"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

// spaCSP allows only the SPA's own scripts, styles and API calls.
const spaCSP = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; " +
	"font-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// spaHandler serves the built SPA for GET and HEAD requests outside /api/.
// Files under /assets/ have content hashes in their names and are cached for
// a year; every other path that is not a file returns index.html, so client
// routes work after a reload.
func spaHandler(files fs.FS, notFound http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if files == nil || (r.Method != http.MethodGet && r.Method != http.MethodHead) || strings.HasPrefix(r.URL.Path, "/api/") {
			notFound(w, r)
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name == "" {
			name = "index.html"
		}
		h := w.Header()
		h.Set("Content-Security-Policy", spaCSP)
		f, err := files.Open(name)
		if err == nil {
			if info, serr := f.Stat(); serr == nil && !info.IsDir() {
				if strings.HasPrefix(name, "assets/") {
					h.Set("Cache-Control", "public, max-age=31536000, immutable")
				} else {
					h.Set("Cache-Control", "no-cache")
				}
				serveFile(w, r, name, f)
				return
			}
			_ = f.Close()
		}
		if path.Ext(name) != "" && !errors.Is(err, fs.ErrNotExist) {
			notFound(w, r)
			return
		}
		if strings.HasPrefix(name, "assets/") || path.Ext(name) != "" {
			notFound(w, r) // a missing asset is a 404, not the app
			return
		}
		index, err := files.Open("index.html")
		if err != nil {
			notFound(w, r)
			return
		}
		h.Set("Cache-Control", "no-cache")
		serveFile(w, r, "index.html", index)
	}
}

func serveFile(w http.ResponseWriter, r *http.Request, name string, f fs.File) {
	defer func() { _ = f.Close() }()
	if rs, ok := f.(io.ReadSeeker); ok {
		http.ServeContent(w, r, name, time.Time{}, rs)
		return
	}
	b, err := io.ReadAll(f)
	if err != nil {
		http.Error(w, "read error", http.StatusInternalServerError)
		return
	}
	http.ServeContent(w, r, name, time.Time{}, strings.NewReader(string(b)))
}
