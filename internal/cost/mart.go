// Package cost owns the cost mart: loading gold mart files into PostgreSQL,
// reconciling the mart with Cost Explorer, and the read queries used by the
// API through the semantic layer.
package cost

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/parquet-go/parquet-go"
)

// MartRow is one row of a gold mart_cost_daily file. DuckDB writes every
// column as optional, so the fields are pointers; amounts and dates are text.
type MartRow struct {
	UsageDate        *string `parquet:"usage_date,optional"`
	BillingAccountID *string `parquet:"billing_account_id,optional"`
	SubAccountID     *string `parquet:"sub_account_id,optional"`
	SubAccountName   *string `parquet:"sub_account_name,optional"`
	ServiceCode      *string `parquet:"service_code,optional"`
	ServiceName      *string `parquet:"service_name,optional"`
	RegionID         *string `parquet:"region_id,optional"`
	ChargeCategory   *string `parquet:"charge_category,optional"`
	UsageType        *string `parquet:"usage_type,optional"`
	PricingCategory  *string `parquet:"pricing_category,optional"`
	CommitmentScope  *string `parquet:"commitment_scope,optional"`
	AllocationTags   *string `parquet:"allocation_tags,optional"`
	Currency         *string `parquet:"currency,optional"`
	BilledCost       *string `parquet:"billed_cost,optional"`
	EffectiveCost    *string `parquet:"effective_cost,optional"`
	ListCost         *string `parquet:"list_cost,optional"`
	LineItems        *int64  `parquet:"line_items,optional"`
	Provider         *string `parquet:"provider,optional"`
	ServiceCategory  *string `parquet:"service_category,optional"`
	ResourceGroup    *string `parquet:"resource_group,optional"`
	ChargeClass      *string `parquet:"charge_class,optional"`
}

// ReadMartFile calls fn for every row of a gold mart file.
func ReadMartFile(path string, fn func(MartRow) error) error {
	f, err := os.Open(path) //nolint:gosec // path comes from the pipeline work directory
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	r := parquet.NewGenericReader[MartRow](f)
	defer func() { _ = r.Close() }()
	buf := make([]MartRow, 1024)
	for {
		n, err := r.Read(buf)
		for i := range n {
			if ferr := fn(buf[i]); ferr != nil {
				return ferr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("cost: read %s: %w", path, err)
		}
	}
}

// NormalizeTags drops null and empty values from a JSON object of tags and
// re-encodes it with sorted keys, so equal tag sets have equal JSON.
func NormalizeTags(raw string) (json.RawMessage, error) {
	if raw == "" {
		return json.RawMessage(`{}`), nil
	}
	var m map[string]*string
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, fmt.Errorf("allocation_tags %q: %w", raw, err)
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if v != nil && *v != "" {
			out[k] = *v
		}
	}
	b, err := json.Marshal(out)
	return b, err
}
