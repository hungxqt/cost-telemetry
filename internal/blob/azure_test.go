package blob

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
)

func TestParseAzureLocation(t *testing.T) {
	loc, err := ParseLocation("azblob://ctdevlake/lake/tenants")
	if err != nil {
		t.Fatal(err)
	}
	if loc.Scheme != "azblob" || loc.Account != "ctdevlake" || loc.Bucket != "lake" || loc.Prefix != "tenants" {
		t.Fatalf("location = %+v", loc)
	}
	if loc.String() != "azblob://ctdevlake/lake/tenants" {
		t.Fatalf("string = %s", loc)
	}
	if l, err := ParseLocation("azblob://ctdevlake/lake"); err != nil || l.Prefix != "" || l.String() != "azblob://ctdevlake/lake" {
		t.Fatalf("no prefix: %+v %v", l, err)
	}
	for _, bad := range []string{
		"azblob://CT/lake", "azblob://ab/lake", "azblob://ctdevlake/", "azblob://ctdevlake/la--ke",
		"azblob://ctdevlake/lake/../x", "azblob://ctdevlake/lake?sig=1",
	} {
		if _, err := ParseLocation(bad); err == nil {
			t.Errorf("ParseLocation(%q) succeeded", bad)
		}
	}
	if _, err := NewAzure(Location{Scheme: "s3", Bucket: "b"}, func(context.Context) (string, error) { return "", nil }, nil); err == nil {
		t.Fatal("NewAzure accepted an s3 location")
	}
}

// fakeBlobService is an in-memory Blob service for one container.
type fakeBlobService struct {
	mu      sync.Mutex
	objects map[string][]byte
	locked  map[string]bool // immutable blobs
}

func (f *fakeBlobService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer tok" || r.Header.Get("x-ms-version") != AzureAPIVersion {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	name, isBlob := strings.CutPrefix(r.URL.Path, "/lake/")
	switch {
	case r.Method == http.MethodGet && r.URL.Query().Get("comp") == "list":
		type item struct {
			Name string `xml:"Name"`
			Size int64  `xml:"Properties>Content-Length"`
		}
		var res struct {
			XMLName xml.Name `xml:"EnumerationResults"`
			Blobs   []item   `xml:"Blobs>Blob"`
		}
		var names []string
		for k := range f.objects {
			if strings.HasPrefix(k, r.URL.Query().Get("prefix")) {
				names = append(names, k)
			}
		}
		sort.Strings(names)
		for _, k := range names {
			res.Blobs = append(res.Blobs, item{Name: k, Size: int64(len(f.objects[k]))})
		}
		_ = xml.NewEncoder(w).Encode(res)
	case isBlob && r.Method == http.MethodPut:
		if r.Header.Get("x-ms-blob-type") != "BlockBlob" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if f.locked[name] {
			w.Header().Set("x-ms-error-code", "BlobImmutableDueToPolicy")
			w.WriteHeader(http.StatusConflict)
			return
		}
		b, _ := io.ReadAll(r.Body)
		if int64(len(b)) != r.ContentLength {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.objects[name] = b
		w.WriteHeader(http.StatusCreated)
	case isBlob && r.Method == http.MethodGet:
		b, ok := f.objects[name]
		if !ok {
			w.Header().Set("x-ms-error-code", "BlobNotFound")
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(b)
	case isBlob && r.Method == http.MethodDelete:
		if _, ok := f.objects[name]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		delete(f.objects, name)
		w.WriteHeader(http.StatusAccepted)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func newFakeStore(t *testing.T) (*Azure, *fakeBlobService) {
	t.Helper()
	svc := &fakeBlobService{objects: map[string][]byte{}, locked: map[string]bool{}}
	srv := httptest.NewServer(svc)
	t.Cleanup(srv.Close)
	s := &Azure{Endpoint: srv.URL, Container: "lake", Root: "cell", HTTP: srv.Client(),
		Token: func(context.Context) (string, error) { return "tok", nil }}
	return s, svc
}

func TestAzureReadWrite(t *testing.T) {
	ctx := context.Background()
	s, svc := newFakeStore(t)
	if err := s.Put(ctx, "tenants/a/x.parquet", bytes.NewReader([]byte("hello")), 5); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, "tenants/a/empty", bytes.NewReader(nil), 0); err != nil {
		t.Fatal(err)
	}
	if string(svc.objects["cell/tenants/a/x.parquet"]) != "hello" {
		t.Fatalf("objects = %v", svc.objects)
	}
	objs, err := s.List(ctx, "tenants/a")
	if err != nil {
		t.Fatal(err)
	}
	if len(objs) != 2 || objs[0].Key != "tenants/a/empty" || objs[1].Size != 5 {
		t.Fatalf("list = %+v", objs)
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
		t.Fatalf("missing get = %v, want ErrNotFound", err)
	}
	if err := s.Delete(ctx, "tenants/a/x.parquet"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "tenants/a/x.parquet"); err != nil {
		t.Fatalf("deleting a missing key: %v", err)
	}
	if s.URI("k") != s.Endpoint+"/lake/cell/k" {
		t.Fatalf("uri = %s", s.URI("k"))
	}
}

func TestAzureRefusals(t *testing.T) {
	ctx := context.Background()
	s, svc := newFakeStore(t)
	svc.locked["cell/audit/1.jsonl"] = true
	err := s.Put(ctx, "audit/1.jsonl", bytes.NewReader([]byte("x")), 1)
	var ae *AzureError
	if !errors.As(err, &ae) || ae.Status != http.StatusConflict || ae.Code != "BlobImmutableDueToPolicy" {
		t.Fatalf("overwrite of an immutable blob: %v", err)
	}
	if err := s.Put(ctx, "../x", bytes.NewReader(nil), 0); err == nil {
		t.Fatal("an invalid key was written")
	}
	if err := s.Put(ctx, "big", bytes.NewReader(nil), maxPutBytes+1); err == nil {
		t.Fatal("an upload above the Put Blob limit was sent")
	}
	ro := *s
	ro.ReadOnly = true
	if err := ro.Put(ctx, "x", bytes.NewReader(nil), 0); err == nil {
		t.Fatal("a read-only store wrote")
	}
	if err := ro.Delete(ctx, "x"); err == nil {
		t.Fatal("a read-only store deleted")
	}
	bad := *s
	bad.Token = func(context.Context) (string, error) { return "wrong", nil }
	if _, err := bad.List(ctx, ""); !errors.As(err, &ae) || ae.Status != http.StatusForbidden {
		t.Fatalf("wrong token: %v", err)
	}
}
