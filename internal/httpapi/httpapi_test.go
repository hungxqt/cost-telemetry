package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hungxqt/cost-telemetry/internal/platform/buildinfo"
)

type fakePinger struct{ err error }

func (f fakePinger) Ping(context.Context) error { return f.err }

func testDeps(logs *bytes.Buffer) Deps {
	return Deps{
		Logger:       slog.New(slog.NewJSONHandler(logs, nil)),
		DB:           fakePinger{},
		Build:        buildinfo.Info{Version: "1.2.3", Commit: "abc", GoVersion: "go1.27"},
		MaxBodyBytes: 16,
		HSTS:         true,
	}
}

func serve(t *testing.T, h http.Handler, method, target string, body string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(context.Background(), method, target, strings.NewReader(body))
	for k, v := range header {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestPublicEndpoints(t *testing.T) {
	var logs bytes.Buffer
	h, err := NewHandler(testDeps(&logs))
	if err != nil {
		t.Fatal(err)
	}

	rec := serve(t, h, http.MethodGet, "/healthz", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok"`) {
		t.Fatalf("healthz: %d %s", rec.Code, rec.Body)
	}

	rec = serve(t, h, http.MethodGet, "/api/v1/version", "", nil)
	var info buildinfo.Info
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil || info.Version != "1.2.3" {
		t.Fatalf("version: %d %s %v", rec.Code, rec.Body, err)
	}

	rec = serve(t, h, http.MethodGet, "/readyz", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("readyz: %d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(logs.String(), `"route":"GET /readyz"`) {
		t.Errorf("access log should record the route pattern, got %s", logs.String())
	}
}

func TestReadinessFailsWhenDatabaseIsDown(t *testing.T) {
	var logs bytes.Buffer
	d := testDeps(&logs)
	d.DB = fakePinger{err: errors.New("connection refused")}
	h, err := NewHandler(d)
	if err != nil {
		t.Fatal(err)
	}
	rec := serve(t, h, http.MethodGet, "/readyz", "", nil)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Content-Type") != "application/problem+json" {
		t.Fatalf("readyz: %d %s", rec.Code, rec.Header())
	}
	if strings.Contains(rec.Body.String(), "connection refused") {
		t.Error("internal error details must not reach the client")
	}
}

func TestSecurityHeadersAndRequestID(t *testing.T) {
	var logs bytes.Buffer
	h, _ := NewHandler(testDeps(&logs))

	rec := serve(t, h, http.MethodGet, "/healthz", "", http.Header{"X-Request-Id": {"lb-123"}})
	for header, want := range map[string]string{
		"X-Content-Type-Options":    "nosniff",
		"X-Frame-Options":           "DENY",
		"Cache-Control":             "no-store",
		"Strict-Transport-Security": "max-age=31536000; includeSubDomains",
		"X-Request-Id":              "lb-123",
	} {
		if got := rec.Header().Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}

	rec = serve(t, h, http.MethodGet, "/healthz", "", http.Header{"X-Request-Id": {"bad id with spaces"}})
	if id := rec.Header().Get("X-Request-Id"); id == "bad id with spaces" || len(id) != 32 {
		t.Errorf("malformed request id must be replaced, got %q", id)
	}
}

func TestUnknownRouteReturnsProblem(t *testing.T) {
	var logs bytes.Buffer
	h, _ := NewHandler(testDeps(&logs))
	rec := serve(t, h, http.MethodGet, "/api/v1/nothing", "", nil)
	var p problem
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusNotFound || p.Code != "not_found" || p.RequestID == "" {
		t.Fatalf("unexpected response %d %+v", rec.Code, p)
	}
}

func TestDefaultDeny(t *testing.T) {
	var logs bytes.Buffer
	called := false
	routes := []Route{{Method: http.MethodGet, Path: "/api/v1/secret", Permission: "costs.view",
		Handler: func(http.ResponseWriter, *http.Request) { called = true }}}
	h, err := newHandler(testDeps(&logs), routes)
	if err != nil {
		t.Fatal(err)
	}
	rec := serve(t, h, http.MethodGet, "/api/v1/secret", "", nil)
	if rec.Code != http.StatusUnauthorized || called {
		t.Fatalf("non-public route must be denied, got %d (handler called: %v)", rec.Code, called)
	}
}

func TestRouteValidation(t *testing.T) {
	var logs bytes.Buffer
	noop := func(http.ResponseWriter, *http.Request) {}
	bad := [][]Route{
		{{Method: http.MethodGet, Path: "/x", Handler: noop}},
		{{Method: http.MethodGet, Path: "/x", Permission: PermissionPublic}},
		{{Method: http.MethodGet, Path: "/x", Permission: PermissionPublic, Handler: noop},
			{Method: http.MethodGet, Path: "/x", Permission: PermissionPublic, Handler: noop}},
	}
	for i, routes := range bad {
		if _, err := newHandler(testDeps(&logs), routes); err == nil {
			t.Errorf("case %d: expected route validation error", i)
		}
	}
}

func TestPanicIsRecovered(t *testing.T) {
	var logs bytes.Buffer
	routes := []Route{{Method: http.MethodGet, Path: "/boom", Permission: PermissionPublic,
		Handler: func(http.ResponseWriter, *http.Request) { panic("sensitive panic detail") }}}
	h, _ := newHandler(testDeps(&logs), routes)
	rec := serve(t, h, http.MethodGet, "/boom", "", nil)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "sensitive panic detail") {
		t.Fatalf("panic must produce a generic 500, got %d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(logs.String(), "panic while serving request") {
		t.Error("panic must be logged")
	}
}

func TestBodyLimit(t *testing.T) {
	var logs bytes.Buffer
	var readErr error
	routes := []Route{{Method: http.MethodPost, Path: "/echo", Permission: PermissionPublic,
		Handler: func(w http.ResponseWriter, r *http.Request) {
			var v map[string]any
			readErr = json.NewDecoder(r.Body).Decode(&v)
		}}}
	h, _ := newHandler(testDeps(&logs), routes)
	serve(t, h, http.MethodPost, "/echo", `{"payload":"longer than sixteen bytes"}`, nil)
	var maxErr *http.MaxBytesError
	if !errors.As(readErr, &maxErr) {
		t.Fatalf("expected MaxBytesError, got %v", readErr)
	}
}
