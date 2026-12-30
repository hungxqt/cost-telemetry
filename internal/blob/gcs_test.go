package blob

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestParseGCSLocation(t *testing.T) {
	loc, err := ParseLocation("gs://ct-a-prod-lake/tenants")
	if err != nil || loc.Scheme != "gs" || loc.Bucket != "ct-a-prod-lake" || loc.Prefix != "tenants" || loc.String() != "gs://ct-a-prod-lake/tenants" {
		t.Fatalf("location = %+v, %v", loc, err)
	}
	for _, bad := range []string{"gs://Bucket", "gs://ab", "gs://google-x", "gs://goog-x", "gs://b/../x", "gs://bucket?x=1"} {
		if _, err := ParseLocation(bad); err == nil {
			t.Errorf("ParseLocation(%q) succeeded", bad)
		}
	}
}

// fakeGCS is an in-memory Cloud Storage JSON API for one bucket.
type fakeGCS struct {
	mu      sync.Mutex
	objects map[string][]byte
	locked  map[string]bool
}

func (f *fakeGCS) fail(w http.ResponseWriter, status int, reason string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": status, "errors": []map[string]string{{"reason": reason}}}})
}

func (f *fakeGCS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer tok" {
		f.fail(w, http.StatusUnauthorized, "required")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	path := r.URL.EscapedPath()
	switch {
	case r.Method == http.MethodPost && path == "/upload/storage/v1/b/lake/o":
		if r.URL.Query().Get("uploadType") != "media" {
			f.fail(w, http.StatusBadRequest, "invalid")
			return
		}
		name := r.URL.Query().Get("name")
		if f.locked[name] {
			f.fail(w, http.StatusForbidden, "retentionPolicyNotMet")
			return
		}
		b, _ := io.ReadAll(r.Body)
		f.objects[name] = b
		_ = json.NewEncoder(w).Encode(map[string]string{"name": name})
	case r.Method == http.MethodGet && path == "/storage/v1/b/lake/o":
		var names []string
		for k := range f.objects {
			if strings.HasPrefix(k, r.URL.Query().Get("prefix")) {
				names = append(names, k)
			}
		}
		sort.Strings(names)
		type item struct {
			Name string `json:"name"`
			Size string `json:"size"`
		}
		var items []item
		for _, k := range names {
			items = append(items, item{Name: k, Size: strconv.Itoa(len(f.objects[k]))})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
	case strings.HasPrefix(path, "/storage/v1/b/lake/o/"):
		name, _ := url.PathUnescape(strings.TrimPrefix(path, "/storage/v1/b/lake/o/"))
		b, ok := f.objects[name]
		switch {
		case !ok:
			f.fail(w, http.StatusNotFound, "notFound")
		case r.Method == http.MethodGet && r.URL.Query().Get("alt") == "media":
			_, _ = w.Write(b)
		case r.Method == http.MethodDelete:
			delete(f.objects, name)
			w.WriteHeader(http.StatusNoContent)
		default:
			f.fail(w, http.StatusBadRequest, "invalid")
		}
	default:
		f.fail(w, http.StatusNotFound, "notFound")
	}
}

func TestGCSReadWrite(t *testing.T) {
	ctx := context.Background()
	svc := &fakeGCS{objects: map[string][]byte{}, locked: map[string]bool{"cell/audit/1.jsonl": true}}
	srv := httptest.NewServer(svc)
	defer srv.Close()
	s := &GCS{Bucket: "lake", Root: "cell", Endpoint: srv.URL, HTTP: srv.Client(), Token: func(context.Context) (string, error) { return "tok", nil }}
	if err := s.Put(ctx, "tenants/a/x.parquet", bytes.NewReader([]byte("hello")), 5); err != nil {
		t.Fatal(err)
	}
	if string(svc.objects["cell/tenants/a/x.parquet"]) != "hello" {
		t.Fatalf("objects = %v", svc.objects)
	}
	objs, err := s.List(ctx, "tenants/a")
	if err != nil || len(objs) != 1 || objs[0].Key != "tenants/a/x.parquet" || objs[0].Size != 5 {
		t.Fatalf("list = %+v, %v", objs, err)
	}
	rc, err := s.Get(ctx, "tenants/a/x.parquet")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(b) != "hello" {
		t.Fatalf("get = %q", b)
	}
	if _, err := s.Get(ctx, "tenants/a/missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if err := s.Delete(ctx, "tenants/a/x.parquet"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "tenants/a/x.parquet"); err != nil {
		t.Fatalf("deleting a missing key: %v", err)
	}
	err = s.Put(ctx, "audit/1.jsonl", bytes.NewReader([]byte("x")), 1)
	var ge *GCSError
	if !errors.As(err, &ge) || ge.Status != http.StatusForbidden || ge.Reason != "retentionPolicyNotMet" {
		t.Fatalf("replacing a retained object: %v", err)
	}
	if s.URI("k") != "gs://lake/cell/k" {
		t.Fatalf("uri = %s", s.URI("k"))
	}
	bad := *s
	bad.Token = func(context.Context) (string, error) { return "wrong", nil }
	if _, err := bad.List(ctx, ""); !errors.As(err, &ge) || ge.Status != http.StatusUnauthorized {
		t.Fatalf("wrong token: %v", err)
	}
}
