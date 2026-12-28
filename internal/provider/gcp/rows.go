package gcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/parquet-go/parquet-go"

	"github.com/hungxqt/cost-telemetry/internal/provider"
)

// Row is one row of a GCP FOCUS delivery as stored in the bronze lake:
// every value is text, as BigQuery returns it, and Tags is a JSON object of
// the resource labels.
type Row struct {
	BilledCost         *string `parquet:"BilledCost,optional"`
	EffectiveCost      *string `parquet:"EffectiveCost,optional"`
	ListCost           *string `parquet:"ListCost,optional"`
	ContractedCost     *string `parquet:"ContractedCost,optional"`
	BillingCurrency    *string `parquet:"BillingCurrency,optional"`
	PricingCurrency    *string `parquet:"PricingCurrency,optional"`
	BillingAccountID   *string `parquet:"BillingAccountId,optional"`
	BillingPeriodStart *string `parquet:"BillingPeriodStart,optional"`
	BillingPeriodEnd   *string `parquet:"BillingPeriodEnd,optional"`
	ChargePeriodStart  *string `parquet:"ChargePeriodStart,optional"`
	ChargePeriodEnd    *string `parquet:"ChargePeriodEnd,optional"`
	ChargeCategory     *string `parquet:"ChargeCategory,optional"`
	ChargeClass        *string `parquet:"ChargeClass,optional"`
	ChargeDescription  *string `parquet:"ChargeDescription,optional"`
	SubAccountID       *string `parquet:"SubAccountId,optional"`
	SubAccountName     *string `parquet:"SubAccountName,optional"`
	ServiceName        *string `parquet:"ServiceName,optional"`
	RegionID           *string `parquet:"RegionId,optional"`
	RegionName         *string `parquet:"RegionName,optional"`
	AvailabilityZone   *string `parquet:"AvailabilityZone,optional"`
	ResourceID         *string `parquet:"ResourceId,optional"`
	ResourceName       *string `parquet:"ResourceName,optional"`
	SkuID              *string `parquet:"SkuId,optional"`
	SkuPriceID         *string `parquet:"SkuPriceId,optional"`
	PricingCategory    *string `parquet:"PricingCategory,optional"`
	PricingQuantity    *string `parquet:"PricingQuantity,optional"`
	PricingUnit        *string `parquet:"PricingUnit,optional"`
	ConsumedQuantity   *string `parquet:"ConsumedQuantity,optional"`
	ConsumedUnit       *string `parquet:"ConsumedUnit,optional"`
	ProviderName       *string `parquet:"ProviderName,optional"`
	PublisherName      *string `parquet:"PublisherName,optional"`
	ServiceID          *string `parquet:"x_ServiceId,optional"`
	CostType           *string `parquet:"x_CostType,optional"`
	ExportTime         *string `parquet:"x_ExportTime,optional"`
	Location           *string `parquet:"x_Location,optional"`
	Tags               *string `parquet:"Tags,optional"`
}

// selectList reads the columns of Row; costs as STRING keep NUMERIC digits
// and timestamps are RFC 3339 in UTC.
const selectList = `CAST(BilledCost AS STRING) AS BilledCost,
  CAST(EffectiveCost AS STRING) AS EffectiveCost,
  CAST(ListCost AS STRING) AS ListCost,
  CAST(ContractedCost AS STRING) AS ContractedCost,
  BillingCurrency, PricingCurrency, BillingAccountId,
  FORMAT_TIMESTAMP('%Y-%m-%dT%H:%M:%SZ', BillingPeriodStart, 'UTC') AS BillingPeriodStart,
  FORMAT_TIMESTAMP('%Y-%m-%dT%H:%M:%SZ', BillingPeriodEnd, 'UTC') AS BillingPeriodEnd,
  FORMAT_TIMESTAMP('%Y-%m-%dT%H:%M:%SZ', ChargePeriodStart, 'UTC') AS ChargePeriodStart,
  FORMAT_TIMESTAMP('%Y-%m-%dT%H:%M:%SZ', ChargePeriodEnd, 'UTC') AS ChargePeriodEnd,
  ChargeCategory, ChargeClass, ChargeDescription, SubAccountId, SubAccountName, ServiceName,
  RegionId, RegionName, AvailabilityZone, ResourceId, ResourceName, SkuId, SkuPriceId, PricingCategory,
  CAST(PricingQuantity AS STRING) AS PricingQuantity, PricingUnit,
  CAST(ConsumedQuantity AS STRING) AS ConsumedQuantity, ConsumedUnit, ProviderName, PublisherName,
  x_ServiceId, x_CostType,
  FORMAT_TIMESTAMP('%Y-%m-%dT%H:%M:%E6SZ', x_ExportTime, 'UTC') AS x_ExportTime,
  x_Location,
  TO_JSON_STRING(x_Labels) AS x_Labels`

// toRow maps a BigQuery row to Row; x_Labels ([{"key":..,"value":..}])
// becomes a JSON object in Tags.
func toRow(cols []string, vals []*string) (Row, error) {
	var r Row
	set := map[string]**string{
		"BilledCost": &r.BilledCost, "EffectiveCost": &r.EffectiveCost, "ListCost": &r.ListCost,
		"ContractedCost": &r.ContractedCost, "BillingCurrency": &r.BillingCurrency, "PricingCurrency": &r.PricingCurrency,
		"BillingAccountId": &r.BillingAccountID, "BillingPeriodStart": &r.BillingPeriodStart, "BillingPeriodEnd": &r.BillingPeriodEnd,
		"ChargePeriodStart": &r.ChargePeriodStart, "ChargePeriodEnd": &r.ChargePeriodEnd, "ChargeCategory": &r.ChargeCategory,
		"ChargeClass": &r.ChargeClass, "ChargeDescription": &r.ChargeDescription, "SubAccountId": &r.SubAccountID,
		"SubAccountName": &r.SubAccountName, "ServiceName": &r.ServiceName, "RegionId": &r.RegionID, "RegionName": &r.RegionName,
		"AvailabilityZone": &r.AvailabilityZone, "ResourceId": &r.ResourceID, "ResourceName": &r.ResourceName, "SkuId": &r.SkuID,
		"SkuPriceId": &r.SkuPriceID, "PricingCategory": &r.PricingCategory, "PricingQuantity": &r.PricingQuantity,
		"PricingUnit": &r.PricingUnit, "ConsumedQuantity": &r.ConsumedQuantity, "ConsumedUnit": &r.ConsumedUnit,
		"ProviderName": &r.ProviderName, "PublisherName": &r.PublisherName, "x_ServiceId": &r.ServiceID, "x_CostType": &r.CostType,
		"x_ExportTime": &r.ExportTime, "x_Location": &r.Location,
	}
	for i, name := range cols {
		if i >= len(vals) {
			break
		}
		if name == "x_Labels" {
			tags, err := LabelsJSON(vals[i])
			if err != nil {
				return r, err
			}
			r.Tags = tags
			continue
		}
		if p, ok := set[name]; ok {
			*p = vals[i]
		}
	}
	return r, nil
}

// LabelsJSON turns the JSON of a repeated key/value record into a JSON
// object. Keys keep their case (GCP label keys are lower case).
func LabelsJSON(raw *string) (*string, error) {
	if raw == nil || *raw == "" || *raw == "null" || *raw == "[]" {
		return nil, nil
	}
	var kv []map[string]*string
	if err := json.Unmarshal([]byte(*raw), &kv); err != nil {
		return nil, fmt.Errorf("gcp: labels %q: %w", *raw, err)
	}
	obj := map[string]string{}
	for _, e := range kv {
		var k, v *string
		for name, val := range e {
			switch strings.ToLower(name) {
			case "key":
				k = val
			case "value":
				v = val
			}
		}
		if k != nil && v != nil {
			obj[*k] = *v
		}
	}
	if len(obj) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	s := string(b)
	return &s, nil
}

// rowWriter writes rows to numbered Parquet files.
type rowWriter struct {
	dir      string
	perFile  int
	files    []provider.LocalFile
	f        *os.File
	w        *parquet.GenericWriter[Row]
	inFile   int
	rows     int64
	finished bool
}

func newRowWriter(dir string, perFile int) *rowWriter {
	if perFile <= 0 {
		perFile = 200000
	}
	return &rowWriter{dir: dir, perFile: perFile}
}

func (w *rowWriter) write(r Row) error {
	if w.w == nil || w.inFile >= w.perFile {
		if err := w.flush(); err != nil {
			return err
		}
		name := fmt.Sprintf("part-%05d.parquet", len(w.files))
		f, err := os.Create(filepath.Join(w.dir, name)) //nolint:gosec // work directory
		if err != nil {
			return err
		}
		w.f, w.w, w.inFile = f, parquet.NewGenericWriter[Row](f, parquet.Compression(&parquet.Zstd)), 0
		w.files = append(w.files, provider.LocalFile{Path: f.Name(), Name: name})
	}
	if _, err := w.w.Write([]Row{r}); err != nil {
		return err
	}
	w.inFile++
	w.rows++
	return nil
}

func (w *rowWriter) flush() error {
	if w.w == nil {
		return nil
	}
	if err := w.w.Close(); err != nil {
		return err
	}
	st, err := w.f.Stat()
	if err != nil {
		return err
	}
	w.files[len(w.files)-1].Bytes = st.Size()
	err = w.f.Close()
	w.w, w.f = nil, nil
	return err
}

func (w *rowWriter) close() ([]provider.LocalFile, error) {
	w.finished = true
	if err := w.flush(); err != nil {
		return nil, err
	}
	return w.files, nil
}

func (w *rowWriter) abort() {
	if w.finished {
		return
	}
	if w.f != nil {
		_ = w.f.Close()
	}
	for _, f := range w.files {
		_ = os.Remove(f.Path)
	}
}

// WriteRows writes rows to Parquet files in dir, as the collector does; the
// synthetic data generator uses it for local sources.
func WriteRows(dir string, rows []Row, perFile int) ([]provider.LocalFile, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	w := newRowWriter(dir, perFile)
	defer w.abort()
	for _, r := range rows {
		if err := w.write(r); err != nil {
			return nil, err
		}
	}
	return w.close()
}

// localCollector reads a local copy of query results for development:
// <dir>/billing_period=YYYY-MM/<watermark>/part-*.parquet, the latest
// watermark of each period being its delivery.
type localCollector struct{ dir string }

func (l *localCollector) Deliveries(_ context.Context, from time.Time) ([]provider.Delivery, error) {
	periods, err := os.ReadDir(l.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, provider.Errorf(provider.StatusNotConfigured, "not_found", "gcp: local export %s does not exist", l.dir)
		}
		return nil, err
	}
	var out []provider.Delivery
	for _, p := range periods {
		label, ok := strings.CutPrefix(p.Name(), "billing_period=")
		if !ok || !p.IsDir() {
			continue
		}
		period, err := time.Parse("2006-01", label)
		if err != nil || period.Before(from) {
			continue
		}
		marks, err := os.ReadDir(filepath.Join(l.dir, p.Name()))
		if err != nil {
			return nil, err
		}
		var names []string
		for _, m := range marks {
			if m.IsDir() {
				names = append(names, m.Name())
			}
		}
		if len(names) == 0 {
			continue
		}
		sort.Strings(names)
		mark := names[len(names)-1]
		files, err := filepath.Glob(filepath.Join(l.dir, p.Name(), mark, "*.parquet"))
		if err != nil || len(files) == 0 {
			continue
		}
		sort.Strings(files)
		d := provider.Delivery{Period: period.UTC(), ID: mark, SchemaVersion: provider.SchemaGCPFOCUS, Format: provider.FormatParquet}
		for _, f := range files {
			st, err := os.Stat(f)
			if err != nil {
				return nil, err
			}
			d.Files = append(d.Files, provider.RemoteFile{Ref: f, Bytes: st.Size()})
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Period.Before(out[j].Period) })
	return out, nil
}

func (l *localCollector) Fetch(_ context.Context, d provider.Delivery, dir string) ([]provider.LocalFile, error) {
	root, err := filepath.Abs(l.dir)
	if err != nil {
		return nil, err
	}
	var out []provider.LocalFile
	for i, f := range d.Files {
		abs, err := filepath.Abs(f.Ref)
		if err != nil {
			return nil, err
		}
		if rel, err := filepath.Rel(root, abs); err != nil || strings.HasPrefix(rel, "..") {
			return nil, fmt.Errorf("gcp: %s is outside the local export", f.Ref)
		}
		name := fmt.Sprintf("%05d-%s", i, filepath.Base(abs))
		dst := filepath.Join(dir, name)
		n, err := copyFile(abs, dst)
		if err != nil {
			return nil, err
		}
		out = append(out, provider.LocalFile{Path: dst, Name: name, Bytes: n})
	}
	return out, nil
}

func copyFile(src, dst string) (int64, error) {
	in, err := os.Open(src) //nolint:gosec // checked to be inside the local export
	if err != nil {
		return 0, err
	}
	defer func() { _ = in.Close() }()
	out, err := os.Create(dst) //nolint:gosec // work directory
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return n, err
}
