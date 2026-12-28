// Package lake defines the layout of a tenant's data lake and how a run is
// published (ADR-0004, docs/architecture.md §8):
//
//	tenants/<tenant_id>/
//	  bronze/<source_id>/<format>/billing_period=YYYY-MM/<delivery_id>/<file>
//	  gold/runs/<run_id>/<table>/source=<source_id>/billing_period=YYYY-MM/<file>
//	  gold/runs/<run_id>/manifest.json
//	  gold/CURRENT
//
// A run writes its files first, then its manifest, then moves CURRENT to the
// run. Readers start from CURRENT and read only files listed in the manifest,
// so they never see a partial run. A run only rewrites the billing periods
// that changed; its manifest carries the other files over from the previous
// run, so a manifest always describes the complete gold data set.
package lake

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/hungxqt/cost-telemetry/internal/blob"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// SchemaVersion is the version of the gold tables and the manifest format.
const SchemaVersion = 1

// Gold table names.
const (
	TableFocusCost     = "focus_cost"
	TableMartCostDaily = "mart_cost_daily"
)

// ErrConcurrentPublish is returned when CURRENT moved since the run started.
var ErrConcurrentPublish = errors.New("lake: CURRENT changed while the run was writing")

var segmentPattern = regexp.MustCompile(`^[A-Za-z0-9._=-]{1,128}$`)

// File is one gold file listed in a manifest.
type File struct {
	Table             string `json:"table"`
	SourceID          string `json:"source_id"`
	BillingPeriod     string `json:"billing_period"` // YYYY-MM
	Key               string `json:"key"`            // relative to the tenant root
	Rows              int64  `json:"rows"`
	Bytes             int64  `json:"bytes"`
	SHA256            string `json:"sha256"`
	SourceExecutionID string `json:"source_execution_id"`
	RunID             string `json:"run_id"` // run that wrote the file
	// SnapshotID and NormalizationVersion trace the file to the source
	// snapshot and the SQL that produced it; empty for files written before.
	SnapshotID           string `json:"snapshot_id,omitempty"`
	NormalizationVersion string `json:"normalization_version,omitempty"`
}

func (f File) partition() string { return f.Table + "|" + f.SourceID + "|" + f.BillingPeriod }

// Manifest lists every gold file of a published run.
type Manifest struct {
	RunID         string    `json:"run_id"`
	SchemaVersion int       `json:"schema_version"`
	CreatedAt     time.Time `json:"created_at"`
	PreviousRunID string    `json:"previous_run_id,omitempty"`
	Files         []File    `json:"files"`
}

// Lookup returns the file of a table partition.
func (m *Manifest) Lookup(table, sourceID, period string) (File, bool) {
	if m == nil {
		return File{}, false
	}
	for _, f := range m.Files {
		if f.Table == table && f.SourceID == sourceID && f.BillingPeriod == period {
			return f, true
		}
	}
	return File{}, false
}

// Next builds the manifest of runID: the files of prev, with every partition
// present in written replaced by the new file.
func Next(prev *Manifest, runID string, written []File) *Manifest {
	replaced := make(map[string]bool, len(written))
	for _, f := range written {
		replaced[f.partition()] = true
	}
	m := &Manifest{RunID: runID, SchemaVersion: SchemaVersion, CreatedAt: time.Now().UTC()}
	if prev != nil {
		m.PreviousRunID = prev.RunID
		for _, f := range prev.Files {
			if !replaced[f.partition()] {
				m.Files = append(m.Files, f)
			}
		}
	}
	m.Files = append(m.Files, written...)
	sort.Slice(m.Files, func(i, j int) bool { return m.Files[i].Key < m.Files[j].Key })
	return m
}

// Lake is the lake of one tenant.
type Lake struct {
	store blob.Store
}

// ForTenant returns the lake of tenant inside root.
func ForTenant(root blob.Store, tenant tenancy.ID) (*Lake, error) {
	if _, err := tenancy.ParseID(tenant.String()); err != nil {
		return nil, err
	}
	s, err := blob.Sub(root, "tenants/"+tenant.String())
	if err != nil {
		return nil, err
	}
	return &Lake{store: s}, nil
}

// Store returns the tenant-rooted store.
func (l *Lake) Store() blob.Store { return l.store }

// Segment returns s if it is safe as one key segment, otherwise a hash of it.
func Segment(s string) string {
	if segmentPattern.MatchString(s) && s != "." && s != ".." {
		return s
	}
	sum := sha256.Sum256([]byte(s))
	return "h-" + hex.EncodeToString(sum[:12])
}

// BronzeKey is the key of a copied CUR 2.0 file.
func BronzeKey(sourceID, period, executionID, name string) string {
	return BronzeKeyOf(sourceID, "cur2", period, executionID, name)
}

// BronzeKeyOf is the key of a copied source file of a given format, for
// example "cur2", "azure-focus" or "gcp-focus".
func BronzeKeyOf(sourceID, format, period, deliveryID, name string) string {
	return blob.Join("bronze", Segment(sourceID), Segment(format), "billing_period="+period, Segment(deliveryID), Segment(name))
}

// GoldKey is the key of a gold file written by runID.
func GoldKey(runID, table, sourceID, period, name string) string {
	return blob.Join("gold", "runs", Segment(runID), table, "source="+Segment(sourceID), "billing_period="+period, Segment(name))
}

func manifestKey(runID string) string {
	return blob.Join("gold", "runs", Segment(runID), "manifest.json")
}

const currentKey = "gold/CURRENT"

// Current returns the published manifest, or nil if nothing was published.
func (l *Lake) Current(ctx context.Context) (*Manifest, error) {
	r, err := l.store.Get(ctx, currentKey)
	if errors.Is(err, blob.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(r, 256))
	_ = r.Close()
	if err != nil {
		return nil, err
	}
	runID := strings.TrimSpace(string(b))
	if Segment(runID) != runID {
		return nil, fmt.Errorf("lake: CURRENT holds an invalid run id %q", runID)
	}
	return l.Manifest(ctx, runID)
}

// Manifest reads the manifest of runID.
func (l *Lake) Manifest(ctx context.Context, runID string) (*Manifest, error) {
	r, err := l.store.Get(ctx, manifestKey(runID))
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	var m Manifest
	if err := json.NewDecoder(io.LimitReader(r, 64<<20)).Decode(&m); err != nil {
		return nil, fmt.Errorf("lake: decode manifest of run %s: %w", runID, err)
	}
	if m.SchemaVersion != SchemaVersion || m.RunID != runID {
		return nil, fmt.Errorf("lake: manifest of run %s has run %q, schema version %d", runID, m.RunID, m.SchemaVersion)
	}
	return &m, nil
}

// Publish writes m and then moves CURRENT to m.RunID. It fails with
// ErrConcurrentPublish if CURRENT no longer points to m.PreviousRunID. The
// pipeline lease makes this a safety net rather than the locking mechanism.
func (l *Lake) Publish(ctx context.Context, m *Manifest) error {
	cur, err := l.Current(ctx)
	if err != nil {
		return err
	}
	curID := ""
	if cur != nil {
		curID = cur.RunID
	}
	if curID != m.PreviousRunID {
		return fmt.Errorf("%w: expected %q, found %q", ErrConcurrentPublish, m.PreviousRunID, curID)
	}
	for _, f := range m.Files {
		if f.Key == "" || f.SHA256 == "" {
			return fmt.Errorf("lake: manifest of run %s lists an incomplete file %+v", m.RunID, f)
		}
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := l.store.Put(ctx, manifestKey(m.RunID), bytes.NewReader(b), int64(len(b))); err != nil {
		return err
	}
	ptr := []byte(m.RunID + "\n")
	return l.store.Put(ctx, currentKey, bytes.NewReader(ptr), int64(len(ptr)))
}

// Upload stores a local file at key and returns its size and SHA-256.
func (l *Lake) Upload(ctx context.Context, key, localPath string) (int64, string, error) {
	f, err := os.Open(localPath) //nolint:gosec // path comes from the pipeline work directory
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return 0, "", err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, "", err
	}
	if err := l.store.Put(ctx, key, f, n); err != nil {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

// Download copies key to localPath and verifies the SHA-256 when one is given.
func (l *Lake) Download(ctx context.Context, key, localPath, wantSHA string) error {
	if _, err := blob.GetFile(ctx, l.store, key, localPath); err != nil {
		return err
	}
	if wantSHA == "" {
		return nil
	}
	f, err := os.Open(localPath) //nolint:gosec // see Upload
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != wantSHA {
		return fmt.Errorf("lake: checksum mismatch for %s: manifest %s, file %s", key, wantSHA, got)
	}
	return nil
}
