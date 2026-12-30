package blob

import (
	"context"
	"encoding/json"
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

var bucketPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,61}[a-z0-9]$`)

// ValidBucket reports whether name is a valid Cloud Storage bucket name
// without dots' domain rules, which the cell does not use.
func ValidBucket(name string) bool {
	return bucketPattern.MatchString(name) && !strings.HasPrefix(name, "goog") && !strings.Contains(name, "..")
}

// GCSError is a non-success response of the Cloud Storage JSON API.
type GCSError struct {
	Status int
	Reason string // errors[0].reason, for example retentionPolicyNotMet
}

func (e *GCSError) Error() string { return fmt.Sprintf("cloud storage: %d %s", e.Status, e.Reason) }

// Unwrap makes a 404 match ErrNotFound.
func (e *GCSError) Unwrap() error {
	if e.Status == http.StatusNotFound {
		return ErrNotFound
	}
	return nil
}

// GCS stores objects in a Cloud Storage bucket with the JSON API and a
// bearer token of the runtime's service account (ADR-0016). Keys are
// relative to Root.
type GCS struct {
	Bucket string
	Root   string
	Token  func(ctx context.Context) (string, error)
	HTTP   *http.Client
	// Endpoint is https://storage.googleapis.com; overridden in tests only.
	Endpoint string
	// MaxObjectBytes bounds one download; default 20 GiB.
	MaxObjectBytes int64
}

var _ Store = (*GCS)(nil)

// NewGCS returns a store for a gs:// location.
func NewGCS(loc Location, token func(context.Context) (string, error), client *http.Client) (*GCS, error) {
	if loc.Scheme != "gs" || !ValidBucket(loc.Bucket) {
		return nil, fmt.Errorf("blob: %s is not a valid gs:// location", loc)
	}
	if token == nil {
		return nil, errors.New("blob: a Cloud Storage store needs a token source")
	}
	return &GCS{Bucket: loc.Bucket, Root: loc.Prefix, Token: token, HTTP: client}, nil
}

func (s *GCS) endpoint() string {
	if s.Endpoint != "" {
		return strings.TrimRight(s.Endpoint, "/")
	}
	return "https://storage.googleapis.com"
}

func (s *GCS) full(key string) string {
	if s.Root == "" {
		return key
	}
	return s.Root + "/" + key
}

func (s *GCS) objectURL(key string) string {
	// The object name is one path segment: its slashes are escaped.
	return s.endpoint() + "/storage/v1/b/" + url.PathEscape(s.Bucket) + "/o/" + url.PathEscape(s.full(key))
}

func (s *GCS) do(ctx context.Context, method, rawURL string, body io.Reader, size int64) (*http.Response, error) {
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
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	client := s.HTTP
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Minute}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cloud storage: %s: %w", method, err)
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	_ = resp.Body.Close()
	var e struct {
		Error struct {
			Errors []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &e)
	ge := &GCSError{Status: resp.StatusCode}
	if len(e.Error.Errors) > 0 {
		ge.Reason = e.Error.Errors[0].Reason
	}
	return nil, ge
}

// Get implements Store.
func (s *GCS) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ValidKey(key); err != nil {
		return nil, err
	}
	resp, err := s.do(ctx, http.MethodGet, s.objectURL(key)+"?alt=media", nil, 0)
	if err != nil {
		return nil, err
	}
	limit := s.MaxObjectBytes
	if limit <= 0 {
		limit = 20 << 30
	}
	if n, err := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64); err == nil && n > limit {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("cloud storage: %s is %d bytes, above %d", key, n, limit)
	}
	return &limitedBody{r: io.LimitReader(resp.Body, limit+1), c: resp.Body, limit: limit, key: key}, nil
}

// List implements Store. It pages with nextPageToken, at most 1000 pages of
// 1000 objects.
func (s *GCS) List(ctx context.Context, prefix string) ([]Object, error) {
	full := s.full(prefix)
	if prefix == "" && s.Root != "" {
		full = s.Root + "/"
	}
	var out []Object
	token := ""
	for page := 0; page < 1000; page++ {
		q := url.Values{"prefix": {full}, "maxResults": {"1000"}, "fields": {"items(name,size),nextPageToken"}}
		if token != "" {
			q.Set("pageToken", token)
		}
		resp, err := s.do(ctx, http.MethodGet, s.endpoint()+"/storage/v1/b/"+url.PathEscape(s.Bucket)+"/o?"+q.Encode(), nil, 0)
		if err != nil {
			return nil, err
		}
		var lr struct {
			Items []struct {
				Name string `json:"name"`
				Size string `json:"size"`
			} `json:"items"`
			NextPageToken string `json:"nextPageToken"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&lr)
		_ = resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("cloud storage: decode list: %w", err)
		}
		for _, it := range lr.Items {
			key := it.Name
			if s.Root != "" {
				var ok bool
				if key, ok = strings.CutPrefix(it.Name, s.Root+"/"); !ok {
					continue
				}
			}
			if ValidKey(key) != nil {
				continue
			}
			size, _ := strconv.ParseInt(it.Size, 10, 64)
			out = append(out, Object{Key: key, Size: size})
		}
		if lr.NextPageToken == "" {
			sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
			return out, nil
		}
		token = lr.NextPageToken
	}
	return nil, errors.New("cloud storage: too many pages")
}

// Put implements Store with one media upload, which replaces an existing
// object atomically. A bucket with a retention policy refuses to replace an
// object younger than the retention period (403 retentionPolicyNotMet).
func (s *GCS) Put(ctx context.Context, key string, body io.ReadSeeker, size int64) error {
	if err := ValidKey(key); err != nil {
		return err
	}
	if size < 0 {
		return fmt.Errorf("cloud storage: negative size for %s", key)
	}
	if _, err := body.Seek(0, io.SeekStart); err != nil {
		return err
	}
	q := url.Values{"uploadType": {"media"}, "name": {s.full(key)}}
	r := io.Reader(http.NoBody)
	if size > 0 {
		r = io.LimitReader(body, size)
	}
	resp, err := s.do(ctx, http.MethodPost, s.endpoint()+"/upload/storage/v1/b/"+url.PathEscape(s.Bucket)+"/o?"+q.Encode(), r, size)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

// Delete implements Store; a missing key is not an error.
func (s *GCS) Delete(ctx context.Context, key string) error {
	if err := ValidKey(key); err != nil {
		return err
	}
	resp, err := s.do(ctx, http.MethodDelete, s.objectURL(key), nil, 0)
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
func (s *GCS) URI(key string) string {
	return "gs://" + s.Bucket + "/" + s.full(key)
}
