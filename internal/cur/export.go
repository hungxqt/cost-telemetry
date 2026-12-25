// Package cur reads AWS Data Exports of the CUR 2.0 table in Parquet format.
//
// Layout of an export (docs: "Understanding export delivery"):
//
//	<bucket>/<prefix>/<export-name>/data/BILLING_PERIOD=YYYY-MM/[<timestamp>-<execution-id>/]<export-name>-00001.snappy.parquet
//	<bucket>/<prefix>/<export-name>/metadata/BILLING_PERIOD=YYYY-MM/<export-name>-Manifest.json
//
// The manifest is delivered after all data files and lists them in dataFiles.
// Its executionId changes with every refresh, which is how a changed billing
// period is detected.
package cur

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/blob"
)

// Column is a column of the export as listed in the manifest.
type Column struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// Manifest is the Manifest.json of one billing period.
type Manifest struct {
	ExecutionID    string   `json:"executionId"`
	ExportARN      string   `json:"exportArn"`
	Columns        []Column `json:"columns"`
	DataFiles      []string `json:"dataFiles"`
	AdditionalInfo struct {
		RowCount int64 `json:"rowCount"`
	} `json:"additionalInfo"`
}

// Export is one Data Export, rooted at <prefix>/<export-name>.
type Export struct {
	store blob.Store
	name  string
}

var exportNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// SplitExportURI splits s3://bucket/prefix/export-name (or file:///dir/export-name)
// into the export root location and the export name.
func SplitExportURI(uri string) (blob.Location, string, error) {
	loc, err := blob.ParseLocation(strings.TrimRight(uri, "/"))
	if err != nil {
		return blob.Location{}, "", err
	}
	var name string
	switch loc.Scheme {
	case "s3":
		name = path.Base(loc.Prefix)
		if loc.Prefix == "" {
			name = ""
		}
	default:
		name = path.Base(loc.Path)
	}
	if !exportNamePattern.MatchString(name) {
		return blob.Location{}, "", fmt.Errorf("cur: export URI %q must end with the export name", uri)
	}
	return loc, name, nil
}

// NewExport returns the export named name whose root is store.
func NewExport(store blob.Store, name string) (*Export, error) {
	if !exportNamePattern.MatchString(name) {
		return nil, fmt.Errorf("cur: invalid export name %q", name)
	}
	return &Export{store: store, name: name}, nil
}

// Name returns the export name.
func (e *Export) Name() string { return e.name }

// Store returns the store rooted at the export.
func (e *Export) Store() blob.Store { return e.store }

var periodSegment = regexp.MustCompile(`^BILLING_PERIOD=(\d{4}-\d{2})$`)

// Periods returns the billing periods that have metadata, oldest first.
func (e *Export) Periods(ctx context.Context) ([]time.Time, error) {
	objs, err := e.store.List(ctx, "metadata/")
	if err != nil {
		return nil, err
	}
	seen := map[time.Time]bool{}
	for _, o := range objs {
		parts := strings.Split(o.Key, "/")
		if len(parts) < 3 {
			continue
		}
		m := periodSegment.FindStringSubmatch(parts[1])
		if m == nil {
			continue
		}
		p, err := ParsePeriod(m[1])
		if err == nil {
			seen[p] = true
		}
	}
	out := make([]time.Time, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
	return out, nil
}

// ParsePeriod parses YYYY-MM into the first instant of the month in UTC.
func ParsePeriod(s string) (time.Time, error) {
	t, err := time.Parse("2006-01", s)
	if err != nil {
		return time.Time{}, fmt.Errorf("cur: invalid billing period %q", s)
	}
	return t.UTC(), nil
}

// FormatPeriod formats a billing period as YYYY-MM.
func FormatPeriod(p time.Time) string { return p.UTC().Format("2006-01") }

// ErrNoManifest is returned when a billing period has no manifest yet.
var ErrNoManifest = errors.New("cur: billing period has no manifest")

// Manifest reads the latest manifest of a billing period.
func (e *Export) Manifest(ctx context.Context, period time.Time) (*Manifest, error) {
	dir := "metadata/BILLING_PERIOD=" + FormatPeriod(period) + "/"
	// The documentation shows both names; overwrite mode uses the first.
	for _, name := range []string{e.name + "-Manifest.json", "Manifest.json"} {
		r, err := e.store.Get(ctx, dir+name)
		if errors.Is(err, blob.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var m Manifest
		err = json.NewDecoder(io.LimitReader(r, 16<<20)).Decode(&m)
		_ = r.Close()
		if err != nil {
			return nil, fmt.Errorf("cur: decode %s: %w", dir+name, err)
		}
		if m.ExecutionID == "" {
			return nil, fmt.Errorf("cur: %s has no executionId", dir+name)
		}
		return &m, nil
	}
	return nil, fmt.Errorf("%w: %s", ErrNoManifest, FormatPeriod(period))
}

var dataFileSuffix = regexp.MustCompile(`^data/BILLING_PERIOD=(\d{4}-\d{2})/([A-Za-z0-9._:-]+/)?[A-Za-z0-9._-]+\.parquet$`)

// DataFileKey maps a dataFiles entry of the manifest to a key under the export
// root. Only Parquet files of the given billing period inside this export are
// accepted, so a manifest cannot point the collector at other objects.
func (e *Export) DataFileKey(uri string, period time.Time) (string, error) {
	marker := "/" + e.name + "/data/"
	i := strings.LastIndex(uri, marker)
	if i < 0 {
		return "", fmt.Errorf("cur: data file %q is not inside export %s", uri, e.name)
	}
	key := uri[i+len(e.name)+2:]
	m := dataFileSuffix.FindStringSubmatch(key)
	if m == nil {
		return "", fmt.Errorf("cur: data file %q is not a Parquet file of the export (CSV exports are not supported)", uri)
	}
	if m[1] != FormatPeriod(period) {
		return "", fmt.Errorf("cur: data file %q belongs to billing period %s, not %s", uri, m[1], FormatPeriod(period))
	}
	if err := blob.ValidKey(key); err != nil {
		return "", err
	}
	return key, nil
}
