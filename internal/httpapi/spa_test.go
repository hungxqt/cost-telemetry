package httpapi

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"
)

func TestSPAIsServedOutsideTheAPI(t *testing.T) {
	var logs bytes.Buffer
	d := testDeps(&logs)
	d.SPA = fstest.MapFS{
		"index.html":          {Data: []byte("<html>app</html>")},
		"assets/index-abc.js": {Data: []byte("console.log(1)")},
		"favicon.svg":         {Data: []byte("<svg/>")},
	}
	h, err := NewHandler(d)
	if err != nil {
		t.Fatal(err)
	}
	rec := serve(t, h, http.MethodGet, "/", "", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "<html>app</html>" || !strings.Contains(rec.Header().Get("Content-Security-Policy"), "script-src 'self'") || rec.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("index: %d %q %v", rec.Code, rec.Body, rec.Header())
	}
	rec = serve(t, h, http.MethodGet, "/assets/index-abc.js", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("asset: %d %v", rec.Code, rec.Header())
	}
	if rec := serve(t, h, http.MethodGet, "/explorer", "", nil); rec.Code != http.StatusOK || rec.Body.String() != "<html>app</html>" {
		t.Errorf("client route: %d", rec.Code)
	}
	for _, p := range []string{"/assets/missing.js", "/api/v1/nope", "/etc/passwd.txt"} {
		if rec := serve(t, h, http.MethodGet, p, "", nil); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
	// ServeMux redirects paths with ".." to their cleaned form before routing.
	if rec := serve(t, h, http.MethodGet, "/../../etc/passwd.txt", "", nil); rec.Code == http.StatusOK {
		t.Errorf("a traversal path was served")
	}
	if rec := serve(t, h, http.MethodPost, "/", "", nil); rec.Code != http.StatusNotFound {
		t.Errorf("POST /: %d", rec.Code)
	}
}
