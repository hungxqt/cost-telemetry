package azure

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/blob"
	"github.com/hungxqt/cost-telemetry/internal/federation"
	"github.com/hungxqt/cost-telemetry/internal/provider"
)

// blobAPIVersion is the Blob service REST version sent with every request.
const blobAPIVersion = "2023-11-03"

// BlobStore reads one container of an Azure Storage account with the Blob
// REST API and a bearer token. It is read-only: Put and Delete fail. Keys
// are relative to root, which is the export directory in the container.
type BlobStore struct {
	// Endpoint is https://<account>.blob.core.windows.net, built from a
	// validated account name (never from user input as a URL).
	Endpoint  string
	Container string
	Root      string // directory inside the container, without slashes at the ends
	Token     func(ctx context.Context) (federation.Token, error)
	HTTP      *http.Client
	// MaxObjectBytes bounds one download; default 20 GiB.
	MaxObjectBytes int64
}

var _ blob.Store = (*BlobStore)(nil)

func (s *BlobStore) full(key string) string {
	if s.Root == "" {
		return key
	}
	return s.Root + "/" + key
}

func (s *BlobStore) do(ctx context.Context, method, rawURL string) (*http.Response, error) {
	tok, err := s.Token(ctx)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok.Value())
	req.Header.Set("x-ms-version", blobAPIVersion)
	req.Header.Set("x-ms-date", time.Now().UTC().Format(http.TimeFormat))
	client := s.HTTP
	if client == nil {
		client = federation.NewHTTPClient(5 * time.Minute)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, provider.Wrap(provider.StatusUnavailable, "blob_unreachable", err, "azure blob")
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	return nil, blobError(resp.StatusCode, resp.Header.Get("x-ms-error-code"), string(body))
}

func blobError(status int, code, body string) error {
	detail := federation.Redact(code)
	if detail == "" {
		detail = federation.Redact(body)
	}
	switch {
	case status == http.StatusNotFound:
		return fmt.Errorf("%w: %s", blob.ErrNotFound, detail)
	case status == http.StatusForbidden || status == http.StatusUnauthorized:
		return provider.Errorf(provider.StatusPermissionDenied, "blob_forbidden",
			"azure blob: access denied (%d %s); grant Storage Blob Data Reader on the container to the identity", status, detail)
	case status == http.StatusTooManyRequests || status >= 500:
		return provider.Errorf(provider.StatusUnavailable, "blob_unavailable", "azure blob: %d %s", status, detail)
	}
	return provider.Errorf(provider.StatusFailed, "blob_error", "azure blob: %d %s", status, detail)
}

// Get implements blob.Store.
func (s *BlobStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := blob.ValidKey(key); err != nil {
		return nil, err
	}
	u := s.Endpoint + "/" + url.PathEscape(s.Container) + "/" + escapePath(s.full(key))
	resp, err := s.do(ctx, http.MethodGet, u)
	if err != nil {
		return nil, err
	}
	limit := s.MaxObjectBytes
	if limit <= 0 {
		limit = 20 << 30
	}
	if n, err := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64); err == nil && n > limit {
		_ = resp.Body.Close()
		return nil, provider.Errorf(provider.StatusFailed, "too_large", "azure blob: %s is %d bytes, above %d", key, n, limit)
	}
	return &limitedBody{r: io.LimitReader(resp.Body, limit+1), c: resp.Body, limit: limit, key: key}, nil
}

type limitedBody struct {
	r     io.Reader
	c     io.Closer
	n     int64
	limit int64
	key   string
}

func (b *limitedBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.n += int64(n)
	if b.n > b.limit {
		return n, fmt.Errorf("azure blob: %s exceeds %d bytes", b.key, b.limit)
	}
	return n, err
}

func (b *limitedBody) Close() error { return b.c.Close() }

func escapePath(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

type listResult struct {
	Blobs struct {
		Blob []struct {
			Name       string `xml:"Name"`
			Properties struct {
				ContentLength int64 `xml:"Content-Length"`
			} `xml:"Properties"`
		} `xml:"Blob"`
	} `xml:"Blobs"`
	NextMarker string `xml:"NextMarker"`
}

// List implements blob.Store. It pages with NextMarker, at most 200 pages
// of 5000 blobs.
func (s *BlobStore) List(ctx context.Context, prefix string) ([]blob.Object, error) {
	full := s.full(prefix)
	if prefix == "" && s.Root != "" {
		full = s.Root + "/"
	}
	var out []blob.Object
	marker := ""
	for page := 0; page < 200; page++ {
		q := url.Values{"restype": {"container"}, "comp": {"list"}, "prefix": {full}, "maxresults": {"5000"}}
		if marker != "" {
			q.Set("marker", marker)
		}
		resp, err := s.do(ctx, http.MethodGet, s.Endpoint+"/"+url.PathEscape(s.Container)+"?"+q.Encode())
		if err != nil {
			return nil, err
		}
		var lr listResult
		err = xml.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&lr)
		_ = resp.Body.Close()
		if err != nil {
			return nil, provider.Wrap(provider.StatusFailed, "blob_list", err, "azure blob: decode list")
		}
		for _, b := range lr.Blobs.Blob {
			key := b.Name
			if s.Root != "" {
				var ok bool
				if key, ok = strings.CutPrefix(b.Name, s.Root+"/"); !ok {
					continue
				}
			}
			if blob.ValidKey(key) != nil {
				continue
			}
			out = append(out, blob.Object{Key: key, Size: b.Properties.ContentLength})
		}
		if lr.NextMarker == "" {
			sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
			return out, nil
		}
		marker = lr.NextMarker
	}
	return nil, errors.New("azure blob: too many pages")
}

// Put implements blob.Store; the customer's container is never written.
func (s *BlobStore) Put(context.Context, string, io.ReadSeeker, int64) error {
	return errors.New("azure blob: read-only store")
}

// Delete implements blob.Store; the customer's container is never written.
func (s *BlobStore) Delete(context.Context, string) error {
	return errors.New("azure blob: read-only store")
}

// URI implements blob.Store.
func (s *BlobStore) URI(key string) string {
	return s.Endpoint + "/" + s.Container + "/" + s.full(key)
}
