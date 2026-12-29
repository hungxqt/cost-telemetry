package blob

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// AzureAPIVersion is the Blob service REST version sent with every request.
const AzureAPIVersion = "2023-11-03"

// maxPutBytes is the largest object one Put Blob request may upload (5000 MiB).
const maxPutBytes = 5000 << 20

var (
	accountPattern   = regexp.MustCompile(`^[a-z0-9]{3,24}$`)
	containerPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)
)

// ValidAccount reports whether name is a valid storage account name.
func ValidAccount(name string) bool { return accountPattern.MatchString(name) }

// ValidContainer reports whether name is a valid Blob container name.
func ValidContainer(name string) bool {
	return containerPattern.MatchString(name) && !strings.Contains(name, "--")
}

// AzureError is a non-success response of the Blob service.
type AzureError struct {
	Status int
	Code   string // x-ms-error-code
	Body   string // at most 4 KiB
}

func (e *AzureError) Error() string {
	detail := e.Code
	if detail == "" {
		detail = strings.TrimSpace(e.Body)
	}
	if len(detail) > 300 {
		detail = detail[:300]
	}
	return fmt.Sprintf("azure blob: %d %s", e.Status, detail)
}

// Unwrap makes a 404 match ErrNotFound.
func (e *AzureError) Unwrap() error {
	if e.Status == http.StatusNotFound {
		return ErrNotFound
	}
	return nil
}

// Azure stores objects in one container of an Azure Storage account with the
// Blob REST API and a bearer token from Microsoft Entra ID (no shared key).
// Keys are relative to Root.
type Azure struct {
	// Endpoint is https://<account>.blob.core.windows.net, built from a
	// validated account name, never taken from user input as a URL.
	Endpoint  string
	Container string
	Root      string // directory inside the container, without slashes at the ends
	Token     func(ctx context.Context) (string, error)
	HTTP      *http.Client
	// ReadOnly makes Put and Delete fail, for customers' export containers.
	ReadOnly bool
	// MaxObjectBytes bounds one download; default 20 GiB.
	MaxObjectBytes int64
	// Classify maps an error response; default returns the *AzureError.
	Classify func(*AzureError) error
	// WrapTransport maps a network error; default wraps it with the method.
	WrapTransport func(error) error
}

var _ Store = (*Azure)(nil)

// NewAzure returns a read-write store for an azblob:// location.
func NewAzure(loc Location, token func(context.Context) (string, error), client *http.Client) (*Azure, error) {
	if loc.Scheme != "azblob" || !ValidAccount(loc.Account) || !ValidContainer(loc.Bucket) {
		return nil, fmt.Errorf("blob: %s is not a valid azblob:// location", loc)
	}
	if token == nil {
		return nil, errors.New("blob: an Azure store needs a token source")
	}
	return &Azure{Endpoint: "https://" + loc.Account + ".blob.core.windows.net", Container: loc.Bucket, Root: loc.Prefix, Token: token, HTTP: client}, nil
}

func (s *Azure) full(key string) string {
	if s.Root == "" {
		return key
	}
	return s.Root + "/" + key
}

func (s *Azure) objectURL(key string) string {
	return s.Endpoint + "/" + url.PathEscape(s.Container) + "/" + escapeSegments(s.full(key))
}

func (s *Azure) client() *http.Client {
	if s.HTTP != nil {
		return s.HTTP
	}
	return &http.Client{Timeout: 30 * time.Minute}
}

func (s *Azure) do(ctx context.Context, method, rawURL string, body io.Reader, size int64, header http.Header) (*http.Response, error) {
	tok, err := s.Token(ctx)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.ContentLength = size
	}
	for k, v := range header {
		req.Header[k] = v
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("x-ms-version", AzureAPIVersion)
	req.Header.Set("x-ms-date", time.Now().UTC().Format(http.TimeFormat))
	resp, err := s.client().Do(req)
	if err != nil {
		if s.WrapTransport != nil {
			return nil, s.WrapTransport(err)
		}
		return nil, fmt.Errorf("azure blob: %s: %w", method, err)
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	e := &AzureError{Status: resp.StatusCode, Code: resp.Header.Get("x-ms-error-code"), Body: string(raw)}
	if s.Classify != nil {
		return nil, s.Classify(e)
	}
	return nil, e
}

// Get implements Store.
func (s *Azure) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ValidKey(key); err != nil {
		return nil, err
	}
	resp, err := s.do(ctx, http.MethodGet, s.objectURL(key), nil, 0, nil)
	if err != nil {
		return nil, err
	}
	limit := s.MaxObjectBytes
	if limit <= 0 {
		limit = 20 << 30
	}
	if n, err := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64); err == nil && n > limit {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("azure blob: %s is %d bytes, above %d", key, n, limit)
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

func escapeSegments(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

type azureList struct {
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

// List implements Store. It pages with NextMarker, at most 200 pages of
// 5000 blobs.
func (s *Azure) List(ctx context.Context, prefix string) ([]Object, error) {
	full := s.full(prefix)
	if prefix == "" && s.Root != "" {
		full = s.Root + "/"
	}
	var out []Object
	marker := ""
	for page := 0; page < 200; page++ {
		q := url.Values{"restype": {"container"}, "comp": {"list"}, "prefix": {full}, "maxresults": {"5000"}}
		if marker != "" {
			q.Set("marker", marker)
		}
		resp, err := s.do(ctx, http.MethodGet, s.Endpoint+"/"+url.PathEscape(s.Container)+"?"+q.Encode(), nil, 0, nil)
		if err != nil {
			return nil, err
		}
		var lr azureList
		err = xml.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&lr)
		_ = resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("azure blob: decode list: %w", err)
		}
		for _, b := range lr.Blobs.Blob {
			key := b.Name
			if s.Root != "" {
				var ok bool
				if key, ok = strings.CutPrefix(b.Name, s.Root+"/"); !ok {
					continue
				}
			}
			if ValidKey(key) != nil {
				continue
			}
			out = append(out, Object{Key: key, Size: b.Properties.ContentLength})
		}
		if lr.NextMarker == "" {
			sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
			return out, nil
		}
		marker = lr.NextMarker
	}
	return nil, errors.New("azure blob: too many pages")
}

var errReadOnly = errors.New("azure blob: read-only store")

// Put implements Store with one Put Blob request, which replaces an existing
// blob atomically. A container with an immutability policy refuses to
// replace a blob under retention.
func (s *Azure) Put(ctx context.Context, key string, body io.ReadSeeker, size int64) error {
	if s.ReadOnly {
		return errReadOnly
	}
	if err := ValidKey(key); err != nil {
		return err
	}
	if size < 0 || size > maxPutBytes {
		return fmt.Errorf("azure blob: %s is %d bytes; one upload takes at most %d", key, size, int64(maxPutBytes))
	}
	if _, err := body.Seek(0, io.SeekStart); err != nil {
		return err
	}
	h := http.Header{}
	h.Set("x-ms-blob-type", "BlockBlob")
	h.Set("Content-Type", "application/octet-stream")
	r := io.Reader(http.NoBody)
	if size > 0 {
		r = io.LimitReader(body, size)
	}
	resp, err := s.do(ctx, http.MethodPut, s.objectURL(key), r, size, h)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

// Delete implements Store; a missing key is not an error.
func (s *Azure) Delete(ctx context.Context, key string) error {
	if s.ReadOnly {
		return errReadOnly
	}
	if err := ValidKey(key); err != nil {
		return err
	}
	h := http.Header{}
	h.Set("x-ms-delete-snapshots", "include")
	resp, err := s.do(ctx, http.MethodDelete, s.objectURL(key), nil, 0, h)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

// URI implements Store.
func (s *Azure) URI(key string) string {
	return s.Endpoint + "/" + s.Container + "/" + s.full(key)
}
