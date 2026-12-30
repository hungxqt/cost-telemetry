// Package blob is a minimal object store used for the data lake and for
// reading customer Data Exports: Amazon S3 in AWS, Azure Blob Storage in an
// Azure cell (ADR-0015), Cloud Storage in a GCP cell (ADR-0016), a local
// directory in development and tests.
//
// Keys are slash-separated, relative to the store root, and never contain
// empty, "." or ".." segments, so a key cannot escape its root.
package blob

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"strings"
)

// ErrNotFound is returned when a key does not exist.
var ErrNotFound = errors.New("blob: not found")

// Object describes a stored object.
type Object struct {
	Key  string
	Size int64
}

// Store reads and writes objects under a root.
type Store interface {
	// Get opens the object at key. The caller closes the reader.
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	// Put stores body at key, replacing any existing object atomically.
	Put(ctx context.Context, key string, body io.ReadSeeker, size int64) error
	// List returns every object whose key starts with prefix, sorted by key.
	List(ctx context.Context, prefix string) ([]Object, error)
	// Delete removes the object at key; a missing key is not an error.
	Delete(ctx context.Context, key string) error
	// URI returns the URI of key, for logs and manifests.
	URI(key string) string
}

// ValidKey reports whether key is a safe relative object key.
func ValidKey(key string) error {
	if key == "" || len(key) > 1024 {
		return fmt.Errorf("blob: invalid key length %d", len(key))
	}
	if strings.HasPrefix(key, "/") || strings.Contains(key, "\\") {
		return fmt.Errorf("blob: key %q must be relative and use forward slashes", key)
	}
	for _, seg := range strings.Split(key, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("blob: key %q has an empty, . or .. segment", key)
		}
	}
	return nil
}

// Join joins key segments with "/".
func Join(parts ...string) string { return path.Join(parts...) }

// Location is a parsed store URI: s3://bucket/prefix, gs://bucket/prefix,
// azblob://account/container/prefix or file:///abs/path.
type Location struct {
	Scheme  string // "s3", "gs", "azblob" or "file"
	Bucket  string // s3, gs: bucket; azblob: container
	Account string // azblob only: storage account
	Prefix  string // key prefix without leading or trailing slash
	Path    string // file only: absolute directory
}

// ParseLocation parses an s3://, gs://, azblob:// or file:// URI.
func ParseLocation(raw string) (Location, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return Location{}, fmt.Errorf("blob: parse %q: %w", raw, err)
	}
	if u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return Location{}, fmt.Errorf("blob: %q must not have a query, fragment or user info", raw)
	}
	switch u.Scheme {
	case "s3":
		if u.Host == "" {
			return Location{}, fmt.Errorf("blob: %q has no bucket", raw)
		}
		prefix := strings.Trim(u.Path, "/")
		if prefix != "" {
			if err := ValidKey(prefix); err != nil {
				return Location{}, err
			}
		}
		return Location{Scheme: "s3", Bucket: u.Host, Prefix: prefix}, nil
	case "gs":
		if !ValidBucket(u.Host) {
			return Location{}, fmt.Errorf("blob: %q has no valid bucket name", raw)
		}
		prefix := strings.Trim(u.Path, "/")
		if prefix != "" {
			if err := ValidKey(prefix); err != nil {
				return Location{}, err
			}
		}
		return Location{Scheme: "gs", Bucket: u.Host, Prefix: prefix}, nil
	case "azblob":
		if !ValidAccount(u.Host) {
			return Location{}, fmt.Errorf("blob: %q has no valid storage account name", raw)
		}
		container, prefix, _ := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
		if !ValidContainer(container) {
			return Location{}, fmt.Errorf("blob: %q has no valid container name", raw)
		}
		prefix = strings.Trim(prefix, "/")
		if prefix != "" {
			if err := ValidKey(prefix); err != nil {
				return Location{}, err
			}
		}
		return Location{Scheme: "azblob", Account: u.Host, Bucket: container, Prefix: prefix}, nil
	case "file":
		if u.Host != "" && u.Host != "localhost" {
			return Location{}, fmt.Errorf("blob: file URI %q must not name a host", raw)
		}
		p := u.Path
		// file:///C:/dir on Windows parses with a leading slash before the drive.
		if len(p) >= 3 && p[0] == '/' && p[2] == ':' {
			p = p[1:]
		}
		absolute := strings.HasPrefix(p, "/") || (len(p) >= 2 && p[1] == ':')
		if !absolute {
			return Location{}, fmt.Errorf("blob: file URI %q must have an absolute path", raw)
		}
		return Location{Scheme: "file", Path: p}, nil
	default:
		return Location{}, fmt.Errorf("blob: unsupported scheme in %q (use s3://, gs://, azblob:// or file://)", raw)
	}
}

// FileURI returns the file:// URI of an absolute local directory, also for
// Windows paths such as C:\dir (file:///C:/dir).
func FileURI(dir string) string {
	p := strings.ReplaceAll(dir, "\\", "/")
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return "file://" + p
}

// String formats the location as a URI.
func (l Location) String() string {
	if l.Scheme == "s3" {
		if l.Prefix == "" {
			return "s3://" + l.Bucket
		}
		return "s3://" + l.Bucket + "/" + l.Prefix
	}
	if l.Scheme == "gs" {
		if l.Prefix == "" {
			return "gs://" + l.Bucket
		}
		return "gs://" + l.Bucket + "/" + l.Prefix
	}
	if l.Scheme == "azblob" {
		if l.Prefix == "" {
			return "azblob://" + l.Account + "/" + l.Bucket
		}
		return "azblob://" + l.Account + "/" + l.Bucket + "/" + l.Prefix
	}
	return "file://" + l.Path
}

// Sub returns a store rooted at prefix inside s.
func Sub(s Store, prefix string) (Store, error) {
	if err := ValidKey(prefix); err != nil {
		return nil, err
	}
	return subStore{s: s, prefix: prefix}, nil
}

type subStore struct {
	s      Store
	prefix string
}

func (p subStore) key(k string) (string, error) {
	if err := ValidKey(k); err != nil {
		return "", err
	}
	return p.prefix + "/" + k, nil
}

func (p subStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	k, err := p.key(key)
	if err != nil {
		return nil, err
	}
	return p.s.Get(ctx, k)
}

func (p subStore) Put(ctx context.Context, key string, body io.ReadSeeker, size int64) error {
	k, err := p.key(key)
	if err != nil {
		return err
	}
	return p.s.Put(ctx, k, body, size)
}

func (p subStore) List(ctx context.Context, prefix string) ([]Object, error) {
	objs, err := p.s.List(ctx, p.prefix+"/"+prefix)
	if err != nil {
		return nil, err
	}
	out := make([]Object, 0, len(objs))
	for _, o := range objs {
		out = append(out, Object{Key: strings.TrimPrefix(o.Key, p.prefix+"/"), Size: o.Size})
	}
	return out, nil
}

func (p subStore) Delete(ctx context.Context, key string) error {
	k, err := p.key(key)
	if err != nil {
		return err
	}
	return p.s.Delete(ctx, k)
}

func (p subStore) URI(key string) string { return p.s.URI(p.prefix + "/" + key) }

// PutFile uploads a local file to key.
func PutFile(ctx context.Context, s Store, key, localPath string) error {
	f, err := os.Open(localPath) //nolint:gosec // path is produced by the pipeline's own work directory
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	return s.Put(ctx, key, f, info.Size())
}

// GetFile downloads key into a new local file at localPath.
func GetFile(ctx context.Context, s Store, key, localPath string) (int64, error) {
	r, err := s.Get(ctx, key)
	if err != nil {
		return 0, err
	}
	defer func() { _ = r.Close() }()
	if err := os.MkdirAll(path.Dir(toSlash(localPath)), 0o750); err != nil {
		return 0, err
	}
	f, err := os.OpenFile(localPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) //nolint:gosec // see PutFile
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(f, r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return n, err
}

func toSlash(p string) string { return strings.ReplaceAll(p, "\\", "/") }
