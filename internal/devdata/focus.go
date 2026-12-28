package devdata

import (
	"compress/gzip"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/parquet-go/parquet-go"

	"github.com/hungxqt/cost-telemetry/internal/platform/money"
	"github.com/hungxqt/cost-telemetry/internal/provider/gcp"
)

// Synthetic FOCUS data for Azure and Google Cloud. Amounts are generated in
// whole micro-units and written as decimal text, so totals are exact and
// tests can compare them with the mart to the last digit. Every name and ID
// is made up and marked as demo data.

// FOCUSSubAccount is a subscription (Azure) or project (GCP) of the estate.
type FOCUSSubAccount struct {
	ID   string
	Name string
}

// FOCUSOptions describes a synthetic FOCUS export.
type FOCUSOptions struct {
	Dir              string    // container root (Azure) or export root (GCP)
	Months           int       // billing periods, ending with the month of Until
	Until            time.Time // end of the data (exclusive)
	BillingAccountID string
	Currency         string // ISO 4217, for example EUR
	SubAccounts      []FOCUSSubAccount
	Seed             uint64
	// Azure only.
	RootPath   string // directory of the export in the container
	ExportName string
	Format     string // "parquet" (default) or "csv"
	Gzip       bool   // csv only
	Schema     string // dataVersion written to the manifest; default 1.0r2
	// IncompleteLast leaves the newest run without its data file, as an
	// export that is still being written.
	IncompleteLast bool
	// Corrections adds a correction of the previous billing period.
	Corrections bool
	// OnlySubAccounts keeps the rows of these sub accounts only, as an
	// export at subscription scope that overlaps a wider export.
	OnlySubAccounts []string
	// Revision makes the runs of a rewritten export newer than the runs
	// written before: each revision submits them a minute later.
	Revision int
}

// FOCUSSummary is what a synthetic FOCUS billing period contains.
type FOCUSSummary struct {
	Period        string                   `json:"billing_period"`
	Delivery      string                   `json:"delivery"`
	Rows          int64                    `json:"rows"`
	Currency      string                   `json:"currency"`
	BilledCost    money.Decimal            `json:"billed_cost"`
	EffectiveCost money.Decimal            `json:"effective_cost"`
	ChargeMonth   map[string]money.Decimal `json:"billed_by_charge_month"`
}

// focusRow is one FOCUS row with text values, the common shape of both
// providers before they are written.
type focusRow struct {
	BilledCost, EffectiveCost, ListCost, ContractedCost   string
	BillingCurrency, BillingAccountID, BillingAccountName string
	BillingPeriodStart, BillingPeriodEnd                  string
	ChargePeriodStart, ChargePeriodEnd                    string
	ChargeCategory, ChargeClass, ChargeDescription        string
	SubAccountID, SubAccountName                          string
	ServiceName, ServiceCategory                          string
	RegionID, RegionName                                  string
	ResourceID, ResourceName, ResourceType                string
	SkuID, PricingCategory, PricingQuantity, PricingUnit  string
	ConsumedQuantity, ConsumedUnit                        string
	CommitmentDiscountID, CommitmentDiscountType          string
	Tags                                                  string
	ResourceGroup, MeterCategory                          string
	ServiceID, CostType, ExportTime                       string
}

type focusService struct {
	name, category, meter, unit, resourceType string
	minMicro, maxMicro                        int64 // daily cost of one resource
	committed                                 bool  // reservations or CUDs cover some of it
}

var azureServices = []focusService{
	{"Virtual Machines", "Compute", "Virtual Machines", "1 Hour", "microsoft.compute/virtualmachines", 2_000_000, 40_000_000, true},
	{"Storage", "Storage", "Storage", "1 GB/Month", "microsoft.storage/storageaccounts", 200_000, 6_000_000, false},
	{"Azure SQL Database", "Databases", "SQL Database", "1 Hour", "microsoft.sql/servers/databases", 3_000_000, 25_000_000, false},
	{"Azure App Service", "Web", "Azure App Service", "1 Hour", "microsoft.web/sites", 500_000, 8_000_000, false},
	{"Bandwidth", "Networking", "Bandwidth", "1 GB", "microsoft.network/publicipaddresses", 50_000, 2_000_000, false},
}

var gcpServices = []focusService{
	{"Compute Engine", "", "", "hour", "", 2_000_000, 35_000_000, true},
	{"Cloud Storage", "", "", "gibibyte month", "", 100_000, 5_000_000, false},
	{"BigQuery", "", "", "tebibyte", "", 300_000, 12_000_000, false},
	{"Cloud SQL", "", "", "hour", "", 2_500_000, 20_000_000, false},
	{"Networking", "", "", "gibibyte", "", 50_000, 1_500_000, false},
}

// micro formats an amount of micro-units as decimal text.
func micro(n int64) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := fmt.Sprintf("%d.%06d", n/1_000_000, n%1_000_000)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	if s == "" {
		s = "0"
	}
	if neg && s != "0" {
		s = "-" + s
	}
	return s
}

func (o *FOCUSOptions) validate() error {
	if o.Dir == "" || o.BillingAccountID == "" || len(o.SubAccounts) == 0 {
		return errors.New("devdata: Dir, BillingAccountID and SubAccounts are required")
	}
	if o.Months < 1 || o.Months > 36 {
		return errors.New("devdata: Months must be between 1 and 36")
	}
	if len(o.Currency) != 3 {
		return errors.New("devdata: Currency must be an ISO 4217 code")
	}
	if o.Until.IsZero() {
		o.Until = time.Now().UTC().Truncate(24 * time.Hour)
	}
	return nil
}

// focusPeriods generates the rows of every billing period.
func focusPeriods(o FOCUSOptions, services []focusService, azure bool) ([]time.Time, map[time.Time][]focusRow) {
	rng := rand.New(rand.NewPCG(o.Seed, 0x666f637573)) //nolint:gosec // synthetic data
	last := time.Date(o.Until.Year(), o.Until.Month(), 1, 0, 0, 0, 0, time.UTC)
	var periods []time.Time
	out := map[time.Time][]focusRow{}
	type res struct {
		svc   focusService
		sub   FOCUSSubAccount
		id    string
		daily int64
		team  string
		env   string
	}
	var estate []res
	teams := []string{"payments", "search", "platform", "data"}
	envs := []string{"prod", "staging", ""}
	for _, sub := range o.SubAccounts {
		for i, svc := range services {
			for k := 0; k < 3; k++ {
				r := res{svc: svc, sub: sub, daily: svc.minMicro + rng.Int64N(svc.maxMicro-svc.minMicro+1),
					team: teams[rng.IntN(len(teams))], env: envs[rng.IntN(len(envs))]}
				if azure {
					r.id = fmt.Sprintf("/subscriptions/%s/resourceGroups/rg-%s/providers/%s/demo-%d-%d", sub.ID, r.team, svc.resourceType, i, k)
				} else {
					r.id = fmt.Sprintf("//demo.googleapis.com/projects/%s/resources/demo-%d-%d", sub.ID, i, k)
				}
				estate = append(estate, r)
			}
		}
	}
	for m := o.Months - 1; m >= 0; m-- {
		period := last.AddDate(0, -m, 0)
		periods = append(periods, period)
		next := period.AddDate(0, 1, 0)
		end := next
		if o.Until.Before(end) {
			end = o.Until
		}
		bps, bpe := period.Format(time.RFC3339), next.Format(time.RFC3339)
		var rows []focusRow
		for day := period; day.Before(end); day = day.AddDate(0, 0, 1) {
			cs, ce := day.Format(time.RFC3339), day.AddDate(0, 0, 1).Format(time.RFC3339)
			for _, r := range estate {
				cost := r.daily + rng.Int64N(r.daily/5+1) - r.daily/10
				list := cost + cost/8
				row := focusRow{
					BillingCurrency: o.Currency, BillingAccountID: o.BillingAccountID, BillingAccountName: "Demo billing account",
					BillingPeriodStart: bps, BillingPeriodEnd: bpe, ChargePeriodStart: cs, ChargePeriodEnd: ce,
					ChargeCategory: "Usage", ChargeDescription: "Demo usage of " + r.svc.name,
					SubAccountID: r.sub.ID, SubAccountName: r.sub.Name, ServiceName: r.svc.name, ServiceCategory: r.svc.category,
					RegionID: "westeurope", RegionName: "West Europe", ResourceID: r.id, ResourceName: filepath.Base(r.id),
					ResourceType: r.svc.resourceType, SkuID: "DEMO-" + strings.ToUpper(strings.ReplaceAll(r.svc.name, " ", "")),
					PricingCategory: "Standard", PricingQuantity: "24", PricingUnit: r.svc.unit, ConsumedQuantity: "24",
					ConsumedUnit: r.svc.unit, MeterCategory: r.svc.meter, ResourceGroup: "rg-" + r.team,
				}
				if !azure {
					row.RegionID, row.RegionName, row.ResourceGroup, row.MeterCategory = "europe-west1", "Belgium", "", ""
					row.ServiceID = "DEMO-SVC-" + strings.ToUpper(strings.ReplaceAll(r.svc.name, " ", "-"))
					row.CostType = "regular"
					row.ExportTime = day.Add(30 * time.Hour).Format("2006-01-02T15:04:05.000000Z")
				}
				tags := map[string]string{"team": r.team}
				if r.env != "" {
					tags["environment"] = r.env
				}
				b, _ := json.Marshal(tags)
				row.Tags = string(b)
				billed, effective := cost, cost
				if r.svc.committed && r.daily%3 == 0 {
					// Covered by a commitment: no billed cost on the usage line,
					// the amortized share in the effective cost.
					row.PricingCategory = "Committed"
					if azure {
						billed, effective = 0, cost*7/10
						row.CommitmentDiscountID = "/providers/Microsoft.Capacity/reservationOrders/demo-order/reservations/demo-ri"
						row.CommitmentDiscountType = "Reservation"
					} else {
						billed, effective = cost*7/10, cost*7/10 // GCP: cost + credits, the CUD credit already applied
					}
				}
				row.BilledCost, row.EffectiveCost, row.ListCost, row.ContractedCost = micro(billed), micro(effective), micro(list), micro(cost)
				rows = append(rows, row)
			}
		}
		// Monthly charges: a reservation purchase (Azure), tax, a credit, a
		// zero-cost row and a correction of the previous period.
		first := period.Format(time.RFC3339)
		sub := o.SubAccounts[0]
		base := focusRow{BillingCurrency: o.Currency, BillingAccountID: o.BillingAccountID, BillingAccountName: "Demo billing account",
			BillingPeriodStart: bps, BillingPeriodEnd: bpe, ChargePeriodStart: first, ChargePeriodEnd: period.AddDate(0, 0, 1).Format(time.RFC3339),
			SubAccountID: sub.ID, SubAccountName: sub.Name, ListCost: "0", ContractedCost: "0", Tags: "{}", ServiceID: "DEMO-SVC-BILLING",
			CostType: "regular", ExportTime: period.Add(30 * time.Hour).Format("2006-01-02T15:04:05.000000Z")}
		if azure {
			p := base
			p.ChargeCategory, p.ServiceName, p.ServiceCategory = "Purchase", "Virtual Machines", "Compute"
			p.ChargeDescription, p.BilledCost, p.EffectiveCost = "Demo reservation purchase", micro(900_000_000), "0"
			p.CommitmentDiscountID, p.CommitmentDiscountType = "/providers/Microsoft.Capacity/reservationOrders/demo-order/reservations/demo-ri", "Reservation"
			rows = append(rows, p)
			c := base
			c.ChargeCategory, c.ServiceName, c.ChargeDescription = "Credit", "Azure credits", "Demo promotional credit"
			c.BilledCost, c.EffectiveCost = micro(-25_000_000), micro(-25_000_000)
			rows = append(rows, c)
		} else {
			c := base
			c.ChargeCategory, c.ServiceName, c.ChargeDescription, c.CostType = "Adjustment", "Support", "Demo billing adjustment", "adjustment"
			c.BilledCost, c.EffectiveCost = micro(-12_500_000), micro(-12_500_000)
			rows = append(rows, c)
		}
		t := base
		t.ChargeCategory, t.ServiceName, t.ChargeDescription, t.CostType = "Tax", "Tax", "Demo tax", "tax"
		t.BilledCost, t.EffectiveCost = micro(31_415_926), micro(31_415_926)
		rows = append(rows, t)
		z := base
		z.ChargeCategory, z.ServiceName, z.ChargeDescription, z.BilledCost, z.EffectiveCost = "Usage", "Storage", "Demo zero-cost usage", "0", "0"
		if !azure {
			z.ServiceName = "Cloud Storage"
		}
		z.PricingCategory, z.ListCost = "Standard", "0"
		rows = append(rows, z)
		if o.Corrections && m < o.Months-1 {
			k := base
			k.ChargeCategory, k.ChargeClass, k.ServiceName, k.ChargeDescription = "Usage", "Correction", services[0].name, "Demo correction of the previous period"
			prev := period.AddDate(0, -1, 0)
			k.ChargePeriodStart, k.ChargePeriodEnd = prev.Format(time.RFC3339), prev.AddDate(0, 0, 1).Format(time.RFC3339)
			k.BilledCost, k.EffectiveCost, k.ListCost, k.PricingCategory = micro(-4_200_000), micro(-4_200_000), micro(-4_200_000), "Standard"
			rows = append(rows, k)
		}
		if len(o.OnlySubAccounts) > 0 {
			keep := map[string]bool{}
			for _, s := range o.OnlySubAccounts {
				keep[s] = true
			}
			kept := rows[:0]
			for _, r := range rows {
				if keep[r.SubAccountID] {
					kept = append(kept, r)
				}
			}
			rows = kept
		}
		out[period] = rows
	}
	return periods, out
}

func summarize(period time.Time, delivery string, rows []focusRow) FOCUSSummary {
	s := FOCUSSummary{Period: period.Format("2006-01"), Delivery: delivery, Rows: int64(len(rows)), ChargeMonth: map[string]money.Decimal{}}
	for _, r := range rows {
		s.Currency = r.BillingCurrency
		b, _ := money.Parse(r.BilledCost)
		e, _ := money.Parse(r.EffectiveCost)
		s.BilledCost = s.BilledCost.Add(b)
		s.EffectiveCost = s.EffectiveCost.Add(e)
		m := r.ChargePeriodStart[:7]
		s.ChargeMonth[m] = s.ChargeMonth[m].Add(b)
	}
	return s
}

// azureColumns is the column order of the synthetic Azure export.
var azureColumns = []string{"BilledCost", "BillingAccountId", "BillingAccountName", "BillingAccountType", "BillingCurrency",
	"BillingPeriodEnd", "BillingPeriodStart", "ChargeCategory", "ChargeClass", "ChargeDescription", "ChargeFrequency",
	"ChargePeriodEnd", "ChargePeriodStart", "CommitmentDiscountId", "CommitmentDiscountType", "ConsumedQuantity", "ConsumedUnit",
	"ContractedCost", "EffectiveCost", "ListCost", "PricingCategory", "PricingQuantity", "PricingUnit", "ProviderName",
	"RegionId", "RegionName", "ResourceId", "ResourceName", "ResourceType", "ServiceCategory", "ServiceName", "SkuId",
	"SubAccountId", "SubAccountName", "Tags", "x_ResourceGroupName", "x_SkuMeterCategory"}

func (r focusRow) azureValues() []string {
	return []string{r.BilledCost, r.BillingAccountID, r.BillingAccountName, "Billing Profile", r.BillingCurrency,
		r.BillingPeriodEnd, r.BillingPeriodStart, r.ChargeCategory, r.ChargeClass, r.ChargeDescription, "Usage-Based",
		r.ChargePeriodEnd, r.ChargePeriodStart, r.CommitmentDiscountID, r.CommitmentDiscountType, r.ConsumedQuantity, r.ConsumedUnit,
		r.ContractedCost, r.EffectiveCost, r.ListCost, r.PricingCategory, r.PricingQuantity, r.PricingUnit, "Microsoft",
		r.RegionID, r.RegionName, r.ResourceID, r.ResourceName, r.ResourceType, r.ServiceCategory, r.ServiceName, r.SkuID,
		r.SubAccountID, r.SubAccountName, r.Tags, r.ResourceGroup, r.MeterCategory}
}

// azureParquetRow is the Parquet shape of the synthetic Azure export.
type azureParquetRow struct {
	BilledCost             *string `parquet:"BilledCost,optional"`
	BillingAccountID       *string `parquet:"BillingAccountId,optional"`
	BillingAccountName     *string `parquet:"BillingAccountName,optional"`
	BillingAccountType     *string `parquet:"BillingAccountType,optional"`
	BillingCurrency        *string `parquet:"BillingCurrency,optional"`
	BillingPeriodEnd       *string `parquet:"BillingPeriodEnd,optional"`
	BillingPeriodStart     *string `parquet:"BillingPeriodStart,optional"`
	ChargeCategory         *string `parquet:"ChargeCategory,optional"`
	ChargeClass            *string `parquet:"ChargeClass,optional"`
	ChargeDescription      *string `parquet:"ChargeDescription,optional"`
	ChargeFrequency        *string `parquet:"ChargeFrequency,optional"`
	ChargePeriodEnd        *string `parquet:"ChargePeriodEnd,optional"`
	ChargePeriodStart      *string `parquet:"ChargePeriodStart,optional"`
	CommitmentDiscountID   *string `parquet:"CommitmentDiscountId,optional"`
	CommitmentDiscountType *string `parquet:"CommitmentDiscountType,optional"`
	ConsumedQuantity       *string `parquet:"ConsumedQuantity,optional"`
	ConsumedUnit           *string `parquet:"ConsumedUnit,optional"`
	ContractedCost         *string `parquet:"ContractedCost,optional"`
	EffectiveCost          *string `parquet:"EffectiveCost,optional"`
	ListCost               *string `parquet:"ListCost,optional"`
	PricingCategory        *string `parquet:"PricingCategory,optional"`
	PricingQuantity        *string `parquet:"PricingQuantity,optional"`
	PricingUnit            *string `parquet:"PricingUnit,optional"`
	ProviderName           *string `parquet:"ProviderName,optional"`
	RegionID               *string `parquet:"RegionId,optional"`
	RegionName             *string `parquet:"RegionName,optional"`
	ResourceID             *string `parquet:"ResourceId,optional"`
	ResourceName           *string `parquet:"ResourceName,optional"`
	ResourceType           *string `parquet:"ResourceType,optional"`
	ServiceCategory        *string `parquet:"ServiceCategory,optional"`
	ServiceName            *string `parquet:"ServiceName,optional"`
	SkuID                  *string `parquet:"SkuId,optional"`
	SubAccountID           *string `parquet:"SubAccountId,optional"`
	SubAccountName         *string `parquet:"SubAccountName,optional"`
	Tags                   *string `parquet:"Tags,optional"`
	ResourceGroupName      *string `parquet:"x_ResourceGroupName,optional"`
	SkuMeterCategory       *string `parquet:"x_SkuMeterCategory,optional"`
}

func (r focusRow) azureParquet() azureParquetRow {
	v := r.azureValues()
	return azureParquetRow{strp(v[0]), strp(v[1]), strp(v[2]), strp(v[3]), strp(v[4]), strp(v[5]), strp(v[6]), strp(v[7]),
		strp(v[8]), strp(v[9]), strp(v[10]), strp(v[11]), strp(v[12]), strp(v[13]), strp(v[14]), strp(v[15]), strp(v[16]),
		strp(v[17]), strp(v[18]), strp(v[19]), strp(v[20]), strp(v[21]), strp(v[22]), strp(v[23]), strp(v[24]), strp(v[25]),
		strp(v[26]), strp(v[27]), strp(v[28]), strp(v[29]), strp(v[30]), strp(v[31]), strp(v[32]), strp(v[33]), strp(v[34]),
		strp(v[35]), strp(v[36])}
}

// WriteAzureFOCUS writes a Cost Management FOCUS export in the layout of
// Blob Storage: <Dir>/<RootPath>/<ExportName>/<YYYYMMDD-YYYYMMDD>/<run>/
// with a manifest.json per run. Every billing period gets two runs: an
// older one and the latest, so that the collector must pick the latest.
func WriteAzureFOCUS(o FOCUSOptions) ([]FOCUSSummary, error) {
	if err := o.validate(); err != nil {
		return nil, err
	}
	if o.ExportName == "" {
		o.ExportName = "demo-focus"
	}
	if o.Schema == "" {
		o.Schema = "1.0r2"
	}
	if o.Format == "" {
		o.Format = "parquet"
	}
	periods, rows := focusPeriods(o, azureServices, true)
	exportDir := strings.Trim(strings.Trim(o.RootPath, "/")+"/"+o.ExportName, "/")
	var out []FOCUSSummary
	for i, period := range periods {
		next := period.AddDate(0, 1, 0)
		folder := period.Format("20060102") + "-" + next.AddDate(0, 0, -1).Format("20060102")
		for run := 0; run < 2; run++ {
			runID := fmt.Sprintf("%08x-0000-4000-8000-%012x", o.Seed&0xffffffff, uint64(i*2+run+1)) //nolint:gosec // demo IDs
			data := rows[period]
			if run == 0 {
				data = data[:len(data)/2] // an older, smaller run of the month
			}
			dir := filepath.Join(o.Dir, filepath.FromSlash(exportDir), folder, runID)
			if err := os.MkdirAll(dir, 0o750); err != nil {
				return nil, err
			}
			name, ext := "part_0_0001", ".parquet"
			if o.Format == "csv" {
				ext = ".csv"
				if o.Gzip {
					ext = ".csv.gz"
				}
			}
			file := filepath.Join(dir, name+ext)
			if err := writeAzureFile(file, o, data); err != nil {
				return nil, err
			}
			st, err := os.Stat(file)
			if err != nil {
				return nil, err
			}
			blobName := exportDir + "/" + folder + "/" + runID + "/" + name + ext
			last := i == len(periods)-1 && run == 1
			if last && o.IncompleteLast {
				if err := os.Remove(file); err != nil {
					return nil, err
				}
			}
			submitted := next.Add(-time.Duration(2-run) * time.Hour)
			if submitted.After(o.Until) {
				submitted = o.Until.Add(-time.Duration(2-run) * time.Hour)
			}
			submitted = submitted.Add(time.Duration(o.Revision) * time.Minute)
			format, compression := "Parquet", "Snappy"
			if o.Format == "csv" {
				format, compression = "Csv", "None"
				if o.Gzip {
					compression = "Gzip"
				}
			}
			m := map[string]any{
				"manifestVersion": "2024-04-01", "byteCount": st.Size(), "blobCount": 1, "dataRowCount": len(data),
				"exportConfig": map[string]any{"exportName": o.ExportName, "resourceId": "/providers/Microsoft.Billing/billingAccounts/" +
					o.BillingAccountID + "/providers/Microsoft.CostManagement/exports/" + o.ExportName,
					"dataVersion": o.Schema, "apiVersion": "2023-07-01-preview", "type": "FocusCost", "timeFrame": "MonthToDate"},
				"deliveryConfig": map[string]any{"partitionData": true, "dataOverwriteBehavior": "CreateNewReport",
					"fileFormat": format, "compressionMode": compression, "rootFolderPath": o.RootPath},
				"runInfo": map[string]any{"executionType": "Scheduled", "submittedTime": submitted.Format(time.RFC3339),
					"runId": runID, "startDate": period.Format("2006-01-02T15:04:05"), "endDate": next.Add(-time.Second).Format("2006-01-02T15:04:05")},
				"blobs": []map[string]any{{"blobName": blobName, "byteCount": st.Size(), "dataRowCount": len(data)}},
			}
			b, err := json.MarshalIndent(m, "", "  ")
			if err != nil {
				return nil, err
			}
			if err := os.WriteFile(filepath.Join(dir, "manifest.json"), b, 0o600); err != nil {
				return nil, err
			}
			if run == 1 {
				out = append(out, summarize(period, runID, data))
			}
		}
	}
	return out, nil
}

func writeAzureFile(path string, o FOCUSOptions, rows []focusRow) error {
	f, err := os.Create(path) //nolint:gosec // synthetic data directory
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if o.Format == "csv" {
		w := csv.NewWriter(f)
		var gz *gzip.Writer
		if o.Gzip {
			gz = gzip.NewWriter(f)
			w = csv.NewWriter(gz)
		}
		if err := w.Write(azureColumns); err != nil {
			return err
		}
		for _, r := range rows {
			if err := w.Write(r.azureValues()); err != nil {
				return err
			}
		}
		w.Flush()
		if err := w.Error(); err != nil {
			return err
		}
		if gz != nil {
			if err := gz.Close(); err != nil {
				return err
			}
		}
		return f.Close()
	}
	w := parquet.NewGenericWriter[azureParquetRow](f, parquet.Compression(&parquet.Snappy))
	batch := make([]azureParquetRow, 0, len(rows))
	for _, r := range rows {
		batch = append(batch, r.azureParquet())
	}
	if _, err := w.Write(batch); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return f.Close()
}

// WriteGCPFOCUS writes local query results of a Cloud Billing FOCUS export:
// <Dir>/billing_period=YYYY-MM/<watermark>/part-*.parquet, the format the
// GCP collector writes to the bronze lake.
func WriteGCPFOCUS(o FOCUSOptions) ([]FOCUSSummary, error) {
	if err := o.validate(); err != nil {
		return nil, err
	}
	periods, rows := focusPeriods(o, gcpServices, false)
	var out []FOCUSSummary
	for _, period := range periods {
		data := rows[period]
		watermark := ""
		for _, r := range data {
			if r.ExportTime > watermark {
				watermark = r.ExportTime
			}
		}
		mark := strings.NewReplacer(":", "", "-", "", ".", "").Replace(watermark) + "-" + strconv.Itoa(len(data))
		dir := filepath.Join(o.Dir, "billing_period="+period.Format("2006-01"), mark)
		grows := make([]gcp.Row, 0, len(data))
		for _, r := range data {
			grows = append(grows, r.gcpRow())
		}
		if _, err := gcp.WriteRows(dir, grows, 50000); err != nil {
			return nil, err
		}
		out = append(out, summarize(period, mark, data))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Period < out[j].Period })
	return out, nil
}

func strp(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (r focusRow) gcpRow() gcp.Row {
	return gcp.Row{
		BilledCost: strp(r.BilledCost), EffectiveCost: strp(r.EffectiveCost), ListCost: strp(r.ListCost),
		ContractedCost: strp(r.ContractedCost), BillingCurrency: strp(r.BillingCurrency), BillingAccountID: strp(r.BillingAccountID),
		BillingPeriodStart: strp(r.BillingPeriodStart), BillingPeriodEnd: strp(r.BillingPeriodEnd),
		ChargePeriodStart: strp(r.ChargePeriodStart), ChargePeriodEnd: strp(r.ChargePeriodEnd), ChargeCategory: strp(r.ChargeCategory),
		ChargeClass: strp(r.ChargeClass), ChargeDescription: strp(r.ChargeDescription), SubAccountID: strp(r.SubAccountID),
		SubAccountName: strp(r.SubAccountName), ServiceName: strp(r.ServiceName), RegionID: strp(r.RegionID), RegionName: strp(r.RegionName),
		ResourceID: strp(r.ResourceID), ResourceName: strp(r.ResourceName), SkuID: strp(r.SkuID), PricingCategory: strp(r.PricingCategory),
		PricingQuantity: strp(r.PricingQuantity), PricingUnit: strp(r.PricingUnit), ConsumedQuantity: strp(r.ConsumedQuantity),
		ConsumedUnit: strp(r.ConsumedUnit), ProviderName: strp("Google Cloud"), ServiceID: strp(r.ServiceID), CostType: strp(r.CostType),
		ExportTime: strp(r.ExportTime), Location: strp(r.RegionID), Tags: strp(r.Tags),
	}
}
