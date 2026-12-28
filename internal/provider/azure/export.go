package azure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/blob"
	"github.com/hungxqt/cost-telemetry/internal/provider"
)

// Manifest is the manifest.json of one export run (manifestVersion
// 2024-04-01). Every run lists its partitioned files; files must be read
// through the manifest, never by guessing names.
type Manifest struct {
	ManifestVersion string `json:"manifestVersion"`
	ByteCount       int64  `json:"byteCount"`
	BlobCount       int64  `json:"blobCount"`
	DataRowCount    int64  `json:"dataRowCount"`
	ExportConfig    struct {
		ExportName  string `json:"exportName"`
		ResourceID  string `json:"resourceId"`
		DataVersion string `json:"dataVersion"`
		APIVersion  string `json:"apiVersion"`
		Type        string `json:"type"`
		TimeFrame   string `json:"timeFrame"`
	} `json:"exportConfig"`
	DeliveryConfig struct {
		PartitionData         bool   `json:"partitionData"`
		DataOverwriteBehavior string `json:"dataOverwriteBehavior"`
		FileFormat            string `json:"fileFormat"`
		CompressionMode       string `json:"compressionMode"`
		RootFolderPath        string `json:"rootFolderPath"`
	} `json:"deliveryConfig"`
	RunInfo struct {
		ExecutionType string `json:"executionType"`
		SubmittedTime string `json:"submittedTime"`
		RunID         string `json:"runId"`
		StartDate     string `json:"startDate"`
		EndDate       string `json:"endDate"`
	} `json:"runInfo"`
	Blobs []struct {
		BlobName     string `json:"blobName"`
		ByteCount    int64  `json:"byteCount"`
		DataRowCount int64  `json:"dataRowCount"`
	} `json:"blobs"`
}

// Schema returns the schema version of the run, for example focus-1.0r2.
func (m Manifest) Schema() string {
	v := strings.TrimSpace(m.ExportConfig.DataVersion)
	if v == "" {
		return "focus-unknown"
	}
	return "focus-" + v
}

// Format returns the provider file format of the run.
func (m Manifest) Format() (string, error) {
	f, c := strings.ToLower(m.DeliveryConfig.FileFormat), strings.ToLower(m.DeliveryConfig.CompressionMode)
	switch {
	case f == "parquet" && (c == "" || c == "none" || c == "snappy"):
		return provider.FormatParquet, nil
	case f == "csv" && (c == "" || c == "none"):
		return provider.FormatCSV, nil
	case f == "csv" && c == "gzip":
		return provider.FormatCSVGzip, nil
	}
	return "", provider.Errorf(provider.StatusSchema, "format_unsupported", "azure: file format %q with compression %q is not supported",
		m.DeliveryConfig.FileFormat, m.DeliveryConfig.CompressionMode)
}

var dateLayouts = []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02T15:04:05.9999999", "2006-01-02"}

func parseDate(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	for _, l := range dateLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("azure: invalid date %q", s)
}

// Period returns the billing month of the run. A run spanning several
// months is refused: exports are configured per month.
func (m Manifest) Period() (time.Time, error) {
	start, err := parseDate(m.RunInfo.StartDate)
	if err != nil {
		return time.Time{}, err
	}
	period := time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, time.UTC)
	if m.RunInfo.EndDate != "" {
		end, err := parseDate(m.RunInfo.EndDate)
		if err != nil {
			return time.Time{}, err
		}
		next := period.AddDate(0, 1, 0)
		if end.After(next) {
			return time.Time{}, fmt.Errorf("azure: export run %s spans %s to %s; configure a monthly or month-to-date export",
				m.RunInfo.RunID, m.RunInfo.StartDate, m.RunInfo.EndDate)
		}
	}
	return period, nil
}

// Export reads the runs of one Cost Management export, rooted at
// <root_path>/<export_name> in the container.
type Export struct {
	Store blob.Store
	// Prefix is the export directory relative to the container, used to
	// map the blob names of the manifest to keys of Store.
	Prefix string
}

// run is a parsed manifest with the keys of its files.
type run struct {
	key       string
	manifest  Manifest
	period    time.Time
	submitted time.Time
	files     []provider.RemoteFile
}

func isManifest(key string) bool {
	b := path.Base(key)
	return b == "manifest.json" || b == "_manifest.json"
}

// Deliveries returns the latest complete run of each billing period from
// from. A run whose files are not all present with their sizes is still
// being written and is skipped.
func (e *Export) Deliveries(ctx context.Context, from time.Time) ([]provider.Delivery, error) {
	objs, err := e.Store.List(ctx, "")
	if err != nil {
		return nil, err
	}
	sizes := make(map[string]int64, len(objs))
	for _, o := range objs {
		sizes[o.Key] = o.Size
	}
	latest := map[time.Time]run{}
	var problems []string
	for _, o := range objs {
		if !isManifest(o.Key) {
			continue
		}
		r, err := e.readRun(ctx, o.Key)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return nil, err
			}
			var pe *provider.Error
			if errors.As(err, &pe) && pe.Status != provider.StatusFailed {
				return nil, err // permission, outage: stop
			}
			problems = append(problems, err.Error())
			continue
		}
		if r.period.Before(from) || !complete(r, sizes) {
			continue
		}
		if cur, ok := latest[r.period]; !ok || r.submitted.After(cur.submitted) {
			latest[r.period] = r
		}
	}
	if len(latest) == 0 && len(problems) > 0 {
		return nil, provider.Errorf(provider.StatusFailed, "manifest_invalid", "azure: no usable export run: %s", strings.Join(problems, "; "))
	}
	out := make([]provider.Delivery, 0, len(latest))
	for _, r := range latest {
		format, err := r.manifest.Format()
		if err != nil {
			return nil, err
		}
		submitted := r.submitted
		rows := r.manifest.DataRowCount
		d := provider.Delivery{Period: r.period, ID: r.manifest.RunInfo.RunID, DeliveredAt: &submitted,
			SchemaVersion: r.manifest.Schema(), Format: format, Files: r.files}
		if rows > 0 {
			d.SourceRows = &rows
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Period.Before(out[j].Period) })
	return out, nil
}

func complete(r run, sizes map[string]int64) bool {
	if len(r.files) == 0 {
		return false
	}
	for _, f := range r.files {
		size, ok := sizes[f.Ref]
		if !ok || (f.Bytes > 0 && size != f.Bytes) {
			return false
		}
	}
	return true
}

func (e *Export) readRun(ctx context.Context, key string) (run, error) {
	rc, err := e.Store.Get(ctx, key)
	if err != nil {
		return run{}, err
	}
	var m Manifest
	err = json.NewDecoder(io.LimitReader(rc, 16<<20)).Decode(&m)
	_ = rc.Close()
	if err != nil {
		return run{}, fmt.Errorf("azure: decode %s: %w", key, err)
	}
	if m.RunInfo.RunID == "" {
		return run{}, fmt.Errorf("azure: %s has no runId", key)
	}
	if t := strings.ToLower(m.ExportConfig.Type); t != "" && t != "focuscost" {
		return run{}, provider.Errorf(provider.StatusSchema, "dataset_unsupported",
			"azure: export %q has dataset %q; create the export with Cost and usage details (FOCUS)", m.ExportConfig.ExportName, m.ExportConfig.Type)
	}
	period, err := m.Period()
	if err != nil {
		return run{}, err
	}
	submitted, err := parseDate(m.RunInfo.SubmittedTime)
	if err != nil {
		submitted = time.Time{}
	}
	r := run{key: key, manifest: m, period: period, submitted: submitted}
	for _, b := range m.Blobs {
		k, err := e.blobKey(b.BlobName)
		if err != nil {
			return run{}, fmt.Errorf("azure: %s: %w", key, err)
		}
		f := provider.RemoteFile{Ref: k, Bytes: b.ByteCount}
		if b.DataRowCount > 0 {
			rows := b.DataRowCount
			f.Rows = &rows
		}
		r.files = append(r.files, f)
	}
	return r, nil
}

// blobKey maps a blob name of the manifest to a key of the store. Only
// files inside the export directory are accepted, so a manifest cannot
// point the collector at other blobs of the container.
func (e *Export) blobKey(name string) (string, error) {
	name = strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(name), " ", ""), "/")
	prefix := strings.Trim(e.Prefix, "/")
	key := name
	if prefix != "" {
		var ok bool
		if key, ok = strings.CutPrefix(name, prefix+"/"); !ok {
			return "", fmt.Errorf("file %q is outside the export directory %q", name, prefix)
		}
	}
	if err := blob.ValidKey(key); err != nil {
		return "", err
	}
	ext := strings.ToLower(path.Ext(key))
	if ext != ".parquet" && ext != ".csv" && ext != ".gz" {
		return "", fmt.Errorf("file %q is not a Parquet or CSV file", name)
	}
	return key, nil
}

// Fetch downloads the files of a delivery into dir.
func (e *Export) Fetch(ctx context.Context, d provider.Delivery, dir string) ([]provider.LocalFile, error) {
	out := make([]provider.LocalFile, 0, len(d.Files))
	for i, f := range d.Files {
		// Names are numbered: partitions of different directories may share a base name.
		name := fmt.Sprintf("%05d-%s", i, path.Base(f.Ref))
		local := filepath.Join(dir, name)
		n, err := blob.GetFile(ctx, e.Store, f.Ref, local)
		if err != nil {
			return nil, err
		}
		if f.Bytes > 0 && n != f.Bytes {
			return nil, provider.Errorf(provider.StatusPartial, "size_mismatch", "azure: %s has %d bytes, the manifest says %d", f.Ref, n, f.Bytes)
		}
		out = append(out, provider.LocalFile{Path: local, Name: name, Bytes: n})
	}
	return out, nil
}
