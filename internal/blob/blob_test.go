package blob

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
)

func TestValidKey(t *testing.T) {
	for _, ok := range []string{"a", "a/b.parquet", "tenants/t1/gold/CURRENT"} {
		if err := ValidKey(ok); err != nil {
			t.Errorf("ValidKey(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "/a", "a//b", "a/../b", "./a", "a\\b", "a/"} {
		if ValidKey(bad) == nil {
			t.Errorf("ValidKey(%q) accepted an unsafe key", bad)
		}
	}
}

func TestParseLocation(t *testing.T) {
	cases := []struct {
		in   string
		want Location
	}{
		{"s3://bucket", Location{Scheme: "s3", Bucket: "bucket"}},
		{"s3://bucket/a/b/", Location{Scheme: "s3", Bucket: "bucket", Prefix: "a/b"}},
		{"file:///data/lake", Location{Scheme: "file", Path: "/data/lake"}},
		{"file:///C:/data/lake", Location{Scheme: "file", Path: "C:/data/lake"}},
	}
	for _, c := range cases {
		got, err := ParseLocation(c.in)
		if err != nil || got != c.want {
			t.Errorf("ParseLocation(%q) = %+v, %v; want %+v", c.in, got, err, c.want)
		}
	}
	for _, bad := range []string{"http://x/y", "s3:///nobucket", "s3://b/a/../c", "file://host/x", "file:relative", "s3://b/x?versionId=1"} {
		if _, err := ParseLocation(bad); err == nil {
			t.Errorf("ParseLocation(%q) accepted an invalid location", bad)
		}
	}
}

func TestFSStore(t *testing.T) {
	ctx := context.Background()
	fs, err := NewFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, err := Sub(fs, "tenants/t1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, "gold/a.txt", bytes.NewReader([]byte("one")), 3); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, "gold/a.txt", bytes.NewReader([]byte("two")), 3); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, "bronze/b.txt", bytes.NewReader([]byte("b")), 1); err != nil {
		t.Fatal(err)
	}
	r, err := s.Get(ctx, "gold/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r)
	_ = r.Close()
	if string(b) != "two" {
		t.Errorf("Get = %q, want the replaced content", b)
	}
	objs, err := s.List(ctx, "gold/")
	if err != nil || len(objs) != 1 || objs[0].Key != "gold/a.txt" || objs[0].Size != 3 {
		t.Errorf("List = %+v, %v", objs, err)
	}
	if _, err := s.Get(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get(missing) error = %v, want ErrNotFound", err)
	}
	if _, err := s.Get(ctx, "../escape"); err == nil {
		t.Error("a key with .. must be rejected")
	}
	if err := s.Delete(ctx, "gold/a.txt"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "gold/a.txt"); err != nil {
		t.Errorf("deleting a missing key: %v", err)
	}
}
