// Package devdata generates synthetic AWS Data Exports (CUR 2.0, Parquet) for
// local development, demos and tests. Column names and Parquet types follow
// CUR 2.0; the data is deterministic for a given seed and contains no real
// identifiers. It is never used with customer data.
//
// Cost columns are IEEE doubles because that is how CUR 2.0 delivers them;
// the transformation converts them to exact decimals (ADR-0011).
package devdata

import (
	"fmt"
	"math/rand/v2"
	"time"
)

// CURRow is a subset (about 50 of the 100+ columns) of the CUR 2.0 table with
// the same names and Parquet types as a Data Exports file. Cost columns are
// doubles, as in the source.
type CURRow struct {
	BillBillType                                      string            `parquet:"bill_bill_type,dict"`
	BillBillingEntity                                 string            `parquet:"bill_billing_entity,dict"`
	BillBillingPeriodStartDate                        time.Time         `parquet:"bill_billing_period_start_date,timestamp(millisecond)"`
	BillBillingPeriodEndDate                          time.Time         `parquet:"bill_billing_period_end_date,timestamp(millisecond)"`
	BillInvoiceID                                     string            `parquet:"bill_invoice_id,dict"`
	BillInvoicingEntity                               string            `parquet:"bill_invoicing_entity,dict"`
	BillPayerAccountID                                string            `parquet:"bill_payer_account_id,dict"`
	BillPayerAccountName                              string            `parquet:"bill_payer_account_name,dict"`
	IdentityLineItemID                                string            `parquet:"identity_line_item_id"`
	IdentityTimeInterval                              string            `parquet:"identity_time_interval,dict"`
	LineItemAvailabilityZone                          *string           `parquet:"line_item_availability_zone,optional,dict"`
	LineItemBlendedCost                               float64           `parquet:"line_item_blended_cost"`
	LineItemBlendedRate                               string            `parquet:"line_item_blended_rate,dict"`
	LineItemCurrencyCode                              string            `parquet:"line_item_currency_code,dict"`
	LineItemLegalEntity                               string            `parquet:"line_item_legal_entity,dict"`
	LineItemLineItemDescription                       string            `parquet:"line_item_line_item_description,dict"`
	LineItemLineItemType                              string            `parquet:"line_item_line_item_type,dict"`
	LineItemOperation                                 string            `parquet:"line_item_operation,dict"`
	LineItemProductCode                               string            `parquet:"line_item_product_code,dict"`
	LineItemResourceID                                *string           `parquet:"line_item_resource_id,optional,dict"`
	LineItemTaxType                                   *string           `parquet:"line_item_tax_type,optional,dict"`
	LineItemUnblendedCost                             float64           `parquet:"line_item_unblended_cost"`
	LineItemUnblendedRate                             string            `parquet:"line_item_unblended_rate,dict"`
	LineItemUsageAccountID                            string            `parquet:"line_item_usage_account_id,dict"`
	LineItemUsageAccountName                          string            `parquet:"line_item_usage_account_name,dict"`
	LineItemUsageAmount                               float64           `parquet:"line_item_usage_amount"`
	LineItemUsageEndDate                              time.Time         `parquet:"line_item_usage_end_date,timestamp(millisecond)"`
	LineItemUsageStartDate                            time.Time         `parquet:"line_item_usage_start_date,timestamp(millisecond)"`
	LineItemUsageType                                 string            `parquet:"line_item_usage_type,dict"`
	PricingCurrency                                   string            `parquet:"pricing_currency,dict"`
	PricingPublicOnDemandCost                         float64           `parquet:"pricing_public_on_demand_cost"`
	PricingPublicOnDemandRate                         string            `parquet:"pricing_public_on_demand_rate,dict"`
	PricingTerm                                       string            `parquet:"pricing_term,dict"`
	PricingUnit                                       string            `parquet:"pricing_unit,dict"`
	Product                                           map[string]string `parquet:"product"`
	ProductInstanceType                               *string           `parquet:"product_instance_type,optional,dict"`
	ProductProductFamily                              string            `parquet:"product_product_family,dict"`
	ProductRegionCode                                 *string           `parquet:"product_region_code,optional,dict"`
	ProductServicecode                                string            `parquet:"product_servicecode,dict"`
	ProductSku                                        string            `parquet:"product_sku,dict"`
	ReservationEffectiveCost                          *float64          `parquet:"reservation_effective_cost,optional"`
	ReservationReservationARN                         *string           `parquet:"reservation_reservation_a_r_n,optional,dict"`
	ReservationUnusedAmortizedUpfrontFeeForBillingPer *float64          `parquet:"reservation_unused_amortized_upfront_fee_for_billing_period,optional"`
	ReservationUnusedRecurringFee                     *float64          `parquet:"reservation_unused_recurring_fee,optional"`
	ResourceTags                                      map[string]string `parquet:"resource_tags"`
	SavingsPlanSavingsPlanARN                         *string           `parquet:"savings_plan_savings_plan_a_r_n,optional,dict"`
	SavingsPlanSavingsPlanEffectiveCost               *float64          `parquet:"savings_plan_savings_plan_effective_cost,optional"`
	SavingsPlanSavingsPlanRate                        *float64          `parquet:"savings_plan_savings_plan_rate,optional"`
	SavingsPlanTotalCommitmentToDate                  *float64          `parquet:"savings_plan_total_commitment_to_date,optional"`
	SavingsPlanUsedCommitment                         *float64          `parquet:"savings_plan_used_commitment,optional"`
}

// CURConfig sizes a synthetic billing period.
type CURConfig struct {
	Accounts            int
	ResourcesPerAccount int
	Hourly              bool
	Month               time.Time // first instant of the billing period, UTC
	// Until, when set, ends the data early (exclusive), as for the current month.
	Until time.Time
	// Seed fixes accounts and resources; the same seed gives the same estate
	// in every month. Usage varies by month.
	Seed uint64
	// Scale multiplies usage, which lets callers model growth over months.
	Scale float64
}

type service struct {
	productCode, serviceCode, productName, family string
	usageType, operation, unit                    string
	instanceTypes                                 []string
	rateMin, rateMax                              float64
	qtyPerHourMin, qtyPerHourMax                  float64
	resourcePrefix                                string
	weight                                        int
	spEligible, riEligible                        bool
}

var services = []service{
	{"AmazonEC2", "AmazonEC2", "Amazon Elastic Compute Cloud", "Compute Instance", "BoxUsage:%s", "RunInstances", "Hrs",
		[]string{"m7g.large", "m7g.xlarge", "c7g.2xlarge", "r7g.large", "t4g.medium", "m6i.large"}, 0.03, 0.45, 1, 1, "i-", 40, true, false},
	{"AmazonEC2", "AmazonEC2", "Amazon Elastic Compute Cloud", "Storage", "EBS:VolumeUsage.gp3", "CreateVolume-Gp3", "GB-Mo",
		nil, 0.08, 0.096, 0.05, 1.4, "vol-", 18, false, false},
	{"AmazonRDS", "AmazonRDS", "Amazon Relational Database Service", "Database Instance", "InstanceUsage:%s", "CreateDBInstance:0014", "Hrs",
		[]string{"db.r7g.large", "db.m7g.large", "db.t4g.medium"}, 0.08, 0.55, 1, 1, "arn:aws:rds:%s:%s:db:db-", 8, false, true},
	{"AmazonS3", "AmazonS3", "Amazon Simple Storage Service", "Storage", "TimedStorage-ByteHrs", "StandardStorage", "GB-Mo",
		nil, 0.023, 0.025, 0.5, 40, "bucket-", 10, false, false},
	{"AWSLambda", "AWSLambda", "AWS Lambda", "Serverless", "Lambda-GB-Second", "Invoke", "Lambda-GB-Second",
		nil, 0.0000133334, 0.0000166667, 100, 9000, "arn:aws:lambda:%s:%s:function:fn-", 8, true, false},
	{"AmazonECS", "AmazonECS", "Amazon Elastic Container Service", "Compute", "Fargate-vCPU-Hours:perCPU", "FargateTask", "hours",
		nil, 0.04048, 0.05056, 0.25, 4, "arn:aws:ecs:%s:%s:task/", 8, true, false},
	{"AmazonCloudWatch", "AmazonCloudWatch", "AmazonCloudWatch", "Storage Snapshot", "TimedStorage-ByteHrs", "HourlyStorageMetering", "GB-Mo",
		nil, 0.03, 0.033, 0.01, 2, "arn:aws:logs:%s:%s:log-group:/app/", 4, false, false},
	{"AmazonVPC", "AmazonVPC", "Amazon Virtual Private Cloud", "NAT Gateway", "NatGateway-Hours", "NatGateway", "Hrs",
		nil, 0.059, 0.062, 1, 1, "arn:aws:ec2:%s:%s:natgateway/nat-", 4, false, false},
}

var regions = []struct {
	code, prefix string
	azs          []string
	weight       int
}{
	{"ap-southeast-1", "APS1-", []string{"ap-southeast-1a", "ap-southeast-1b", "ap-southeast-1c"}, 70},
	{"us-east-1", "", []string{"us-east-1a", "us-east-1b"}, 20},
	{"ap-northeast-1", "APN1-", []string{"ap-northeast-1a", "ap-northeast-1c"}, 10},
}

var (
	projects     = makeNames("project", 30)
	environments = []string{"prod", "stg", "dev"}
	teams        = makeNames("team", 8)
)

func makeNames(prefix string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%s-%02d", prefix, i+1)
	}
	return out
}

type resource struct {
	svc          *service
	id           *string
	region       string
	regionPrefix string
	az           *string
	instanceType *string
	usageType    string
	rate         float64
	qtyPerHour   float64
	tags         map[string]string
	spCovered    bool
	riCovered    bool
	// Precomputed per resource so generation does not allocate per row.
	product            map[string]string
	sku, desc, rateStr string
}

type account struct {
	id, name  string
	resources []resource
	spARN     *string
	riARN     *string
}

// GenerateCUR emits every line item of one billing period, in time order per
// account. Rows passed to emit are reused; emit must copy what it keeps.
func GenerateCUR(cfg CURConfig, emit func(*CURRow) error) error {
	// Deterministic, non-cryptographic randomness is the point: same seed, same data.
	structure := rand.New(rand.NewPCG(cfg.Seed, cfg.Seed^0x9e3779b97f4a7c15)) //nolint:gosec // synthetic data only
	periodStart := cfg.Month.UTC()
	periodEnd := periodStart.AddDate(0, 1, 0)
	dataEnd := periodEnd
	if !cfg.Until.IsZero() && cfg.Until.Before(periodEnd) {
		dataEnd = cfg.Until.UTC()
	}
	scale := cfg.Scale
	if scale <= 0 {
		scale = 1
	}
	payer := "210000000000"
	accounts := makeAccounts(structure, cfg, payer)
	monthSeed := cfg.Seed ^ uint64(periodStart.Year()*12+int(periodStart.Month())) //nolint:gosec // positive by construction
	rng := rand.New(rand.NewPCG(monthSeed, monthSeed^0xd1b54a32d192ed03))          //nolint:gosec // synthetic data only

	slot := 24 * time.Hour
	if cfg.Hourly {
		slot = time.Hour
	}
	slotHours := slot.Hours()

	base := CURRow{
		BillBillType:               "Anniversary",
		BillBillingEntity:          "AWS",
		BillBillingPeriodStartDate: periodStart,
		BillBillingPeriodEndDate:   periodEnd,
		BillInvoicingEntity:        "Amazon Web Services, Inc.",
		BillPayerAccountID:         payer,
		BillPayerAccountName:       "payer",
		LineItemCurrencyCode:       "USD",
		LineItemLegalEntity:        "Amazon Web Services, Inc.",
		PricingCurrency:            "USD",
		PricingTerm:                "OnDemand",
	}
	row := base
	var seq uint64
	next := func() *CURRow {
		row = base
		seq++
		row.IdentityLineItemID = fmt.Sprintf("%016x%08x", rng.Uint64(), seq)
		return &row
	}

	for ai := range accounts {
		acc := &accounts[ai]
		for t := periodStart; t.Before(dataEnd); t = t.Add(slot) {
			interval := t.Format(time.RFC3339) + "/" + t.Add(slot).Format(time.RFC3339)
			for ri := range acc.resources {
				res := &acc.resources[ri]
				qty := res.qtyPerHour * slotHours * scale * (0.8 + 0.4*rng.Float64())
				od := qty * res.rate
				r := next()
				fillUsage(r, acc, res, t, t.Add(slot), interval, qty, od)
				switch {
				case res.spCovered:
					r.LineItemLineItemType = "SavingsPlanCoveredUsage"
					r.PricingTerm = "Savings Plan"
					eff := od * 0.72
					rate := res.rate * 0.72
					r.SavingsPlanSavingsPlanARN = acc.spARN
					r.SavingsPlanSavingsPlanEffectiveCost = &eff
					r.SavingsPlanSavingsPlanRate = &rate
					if err := emit(r); err != nil {
						return err
					}
					n := next()
					fillUsage(n, acc, res, t, t.Add(slot), interval, qty, 0)
					n.LineItemLineItemType = "SavingsPlanNegation"
					n.PricingTerm = "Savings Plan"
					n.LineItemUnblendedCost = -od
					n.LineItemBlendedCost = -od
					n.PricingPublicOnDemandCost = 0
					n.SavingsPlanSavingsPlanARN = acc.spARN
					if err := emit(n); err != nil {
						return err
					}
					continue
				case res.riCovered:
					r.LineItemLineItemType = "DiscountedUsage"
					r.PricingTerm = "Reserved"
					r.LineItemUnblendedCost = 0
					r.LineItemBlendedCost = 0
					r.LineItemUnblendedRate = "0"
					eff := od * 0.6
					r.ReservationEffectiveCost = &eff
					r.ReservationReservationARN = acc.riARN
				}
				if err := emit(r); err != nil {
					return err
				}
			}
			if err := emitAccountSlot(next, emit, rng, acc, t, t.Add(slot), interval, slotHours); err != nil {
				return err
			}
		}
		if dataEnd.Equal(periodEnd) {
			if err := emitAccountMonth(next, emit, rng, acc, periodStart, periodEnd); err != nil {
				return err
			}
		}
	}
	return nil
}

func makeAccounts(rng *rand.Rand, cfg CURConfig, payer string) []account {
	accounts := make([]account, cfg.Accounts)
	for i := range accounts {
		acc := &accounts[i]
		acc.id = fmt.Sprintf("%012d", 210000000100+i*1013)
		if i == 0 {
			acc.id = payer
		}
		acc.name = fmt.Sprintf("workload-%02d", i+1)
		if rng.Float64() < 0.6 {
			s := fmt.Sprintf("arn:aws:savingsplans::%s:savingsplan/sp-%08x", payer, rng.Uint32())
			acc.spARN = &s
		}
		if rng.Float64() < 0.4 {
			s := fmt.Sprintf("arn:aws:rds:ap-southeast-1:%s:ri:ri-%08x", payer, rng.Uint32())
			acc.riARN = &s
		}
		acc.resources = make([]resource, cfg.ResourcesPerAccount)
		for j := range acc.resources {
			acc.resources[j] = makeResource(rng, acc, j)
		}
	}
	return accounts
}

func makeResource(rng *rand.Rand, acc *account, j int) resource {
	svc := pickService(rng)
	reg := pickRegion(rng)
	res := resource{svc: svc, region: reg.code, regionPrefix: reg.prefix}
	az := reg.azs[rng.IntN(len(reg.azs))]
	res.az = &az
	res.usageType = reg.prefix + svc.usageType
	if len(svc.instanceTypes) > 0 {
		it := svc.instanceTypes[rng.IntN(len(svc.instanceTypes))]
		res.instanceType = &it
		res.usageType = reg.prefix + fmt.Sprintf(svc.usageType, it)
	}
	var id string
	switch svc.resourcePrefix {
	case "i-", "vol-":
		id = fmt.Sprintf("%s%017x", svc.resourcePrefix, rng.Uint64()&0x1ffffffffffffff)
	case "bucket-":
		id = fmt.Sprintf("bucket-%s-%04d", acc.name, j)
	default:
		id = fmt.Sprintf(svc.resourcePrefix, reg.code, acc.id) + fmt.Sprintf("%04d", j)
	}
	res.id = &id
	res.rate = svc.rateMin + (svc.rateMax-svc.rateMin)*rng.Float64()
	res.qtyPerHour = svc.qtyPerHourMin + (svc.qtyPerHourMax-svc.qtyPerHourMin)*rng.Float64()
	if svc.unit == "GB-Mo" {
		res.qtyPerHour /= 730 // monthly unit metered per hour
	}
	res.tags = map[string]string{}
	if rng.Float64() < 0.85 {
		res.tags["user_project"] = projects[rng.IntN(len(projects))]
		res.tags["user_environment"] = environments[rng.IntN(len(environments))]
	}
	if rng.Float64() < 0.6 {
		res.tags["user_team"] = teams[rng.IntN(len(teams))]
	}
	res.spCovered = svc.spEligible && acc.spARN != nil && rng.Float64() < 0.5
	res.riCovered = svc.riEligible && acc.riARN != nil && rng.Float64() < 0.6
	res.product = map[string]string{"product_name": svc.productName, "region": res.region}
	if res.instanceType != nil {
		res.product["instance_type"] = *res.instanceType
	}
	res.sku = fmt.Sprintf("SKU-%s-%s", svc.serviceCode, res.usageType)
	res.desc = fmt.Sprintf("$%.4f per %s for %s", res.rate, svc.unit, res.usageType)
	res.rateStr = fmt.Sprintf("%.10f", res.rate)
	return res
}

func pickService(rng *rand.Rand) *service {
	total := 0
	for i := range services {
		total += services[i].weight
	}
	n := rng.IntN(total)
	for i := range services {
		if n < services[i].weight {
			return &services[i]
		}
		n -= services[i].weight
	}
	return &services[0]
}

func pickRegion(rng *rand.Rand) struct {
	code, prefix string
	azs          []string
	weight       int
} {
	n := rng.IntN(100)
	for _, r := range regions {
		if n < r.weight {
			return r
		}
		n -= r.weight
	}
	return regions[0]
}

func fillUsage(r *CURRow, acc *account, res *resource, start, end time.Time, interval string, qty, od float64) {
	svc := res.svc
	r.IdentityTimeInterval = interval
	r.LineItemUsageAccountID = acc.id
	r.LineItemUsageAccountName = acc.name
	r.LineItemLineItemType = "Usage"
	r.LineItemProductCode = svc.productCode
	r.ProductServicecode = svc.serviceCode
	r.ProductProductFamily = svc.family
	r.ProductSku = res.sku
	r.LineItemUsageType = res.usageType
	r.LineItemOperation = svc.operation
	r.LineItemLineItemDescription = res.desc
	r.LineItemUsageStartDate = start
	r.LineItemUsageEndDate = end
	r.LineItemUsageAmount = qty
	r.LineItemUnblendedCost = od
	r.LineItemBlendedCost = od
	r.LineItemUnblendedRate = res.rateStr
	r.LineItemBlendedRate = res.rateStr
	r.PricingPublicOnDemandCost = od
	r.PricingPublicOnDemandRate = res.rateStr
	r.PricingUnit = svc.unit
	r.LineItemResourceID = res.id
	r.LineItemAvailabilityZone = res.az
	r.ProductInstanceType = res.instanceType
	r.ProductRegionCode = &res.region
	r.Product = res.product
	r.ResourceTags = res.tags
}

// emitAccountSlot adds the per-account lines of one time slot: data transfer
// without a resource ID and, once a day, the Savings Plan recurring fee.
func emitAccountSlot(next func() *CURRow, emit func(*CURRow) error, rng *rand.Rand, acc *account,
	start, end time.Time, interval string, slotHours float64) error {
	r := next()
	gb := (0.5 + 20*rng.Float64()) * slotHours / 24
	rate := 0.09 + 0.03*rng.Float64()
	cost := gb * rate
	r.IdentityTimeInterval = interval
	r.LineItemUsageAccountID = acc.id
	r.LineItemUsageAccountName = acc.name
	r.LineItemLineItemType = "Usage"
	r.LineItemProductCode = "AmazonEC2"
	r.ProductServicecode = "AWSDataTransfer"
	r.ProductProductFamily = "Data Transfer"
	r.ProductSku = "SKU-AWSDataTransfer-APS1-DataTransfer-Out-Bytes"
	r.LineItemUsageType = "APS1-DataTransfer-Out-Bytes"
	r.LineItemOperation = "RunInstances"
	r.LineItemLineItemDescription = "data transfer out to the Internet"
	r.LineItemUsageStartDate = start
	r.LineItemUsageEndDate = end
	r.LineItemUsageAmount = gb
	r.LineItemUnblendedCost = cost
	r.LineItemBlendedCost = cost
	r.LineItemUnblendedRate = fmt.Sprintf("%.10f", rate)
	r.LineItemBlendedRate = r.LineItemUnblendedRate
	r.PricingPublicOnDemandCost = cost
	r.PricingPublicOnDemandRate = r.LineItemUnblendedRate
	r.PricingUnit = "GB"
	region := "ap-southeast-1"
	r.ProductRegionCode = &region
	r.Product = map[string]string{"product_name": "AWS Data Transfer", "region": region}
	r.ResourceTags = map[string]string{}
	if err := emit(r); err != nil {
		return err
	}

	if acc.spARN == nil || start.Hour() != 0 {
		return nil
	}
	f := next()
	commit := 40 + 10*rng.Float64()
	used := commit * (0.85 + 0.15*rng.Float64())
	f.IdentityTimeInterval = interval
	f.LineItemUsageAccountID = acc.id
	f.LineItemUsageAccountName = acc.name
	f.LineItemLineItemType = "SavingsPlanRecurringFee"
	f.LineItemProductCode = "ComputeSavingsPlans"
	f.ProductServicecode = "ComputeSavingsPlans"
	f.ProductProductFamily = "Savings Plans"
	f.ProductSku = "SKU-ComputeSavingsPlans"
	f.LineItemUsageType = "ComputeSP:1yrNoUpfront"
	f.LineItemOperation = "SavingsPlanRecurringFee"
	f.LineItemLineItemDescription = "Savings Plan recurring fee"
	f.LineItemUsageStartDate = start
	f.LineItemUsageEndDate = start.Add(24 * time.Hour)
	f.LineItemUsageAmount = 24
	f.LineItemUnblendedCost = commit
	f.LineItemBlendedCost = commit
	f.LineItemUnblendedRate = fmt.Sprintf("%.10f", commit/24)
	f.LineItemBlendedRate = f.LineItemUnblendedRate
	f.PricingTerm = "Savings Plan"
	f.PricingUnit = "Hrs"
	f.Product = map[string]string{"product_name": "Savings Plans for AWS Compute usage"}
	f.ResourceTags = map[string]string{}
	f.SavingsPlanSavingsPlanARN = acc.spARN
	f.SavingsPlanTotalCommitmentToDate = &commit
	f.SavingsPlanUsedCommitment = &used
	return emit(f)
}

// emitAccountMonth adds monthly lines: RI fee, tax and an occasional credit.
func emitAccountMonth(next func() *CURRow, emit func(*CURRow) error, rng *rand.Rand, acc *account,
	periodStart, periodEnd time.Time) error {
	interval := periodStart.Format(time.RFC3339) + "/" + periodEnd.Format(time.RFC3339)
	monthly := func(kind, product, family, usageType, desc string, cost float64) *CURRow {
		r := next()
		r.IdentityTimeInterval = interval
		r.LineItemUsageAccountID = acc.id
		r.LineItemUsageAccountName = acc.name
		r.LineItemLineItemType = kind
		r.LineItemProductCode = product
		r.ProductServicecode = product
		r.ProductProductFamily = family
		r.ProductSku = "SKU-" + product + "-" + kind
		r.LineItemUsageType = usageType
		r.LineItemOperation = kind
		r.LineItemLineItemDescription = desc
		r.LineItemUsageStartDate = periodStart
		r.LineItemUsageEndDate = periodEnd
		r.LineItemUnblendedCost = cost
		r.LineItemBlendedCost = cost
		r.LineItemUnblendedRate = ""
		r.Product = map[string]string{"product_name": product}
		r.ResourceTags = map[string]string{}
		return r
	}
	if acc.riARN != nil {
		fee := 300 + 200*rng.Float64()
		unusedUpfront := fee * 0.05 * rng.Float64()
		unusedRecurring := fee * 0.05 * rng.Float64()
		r := monthly("RIFee", "AmazonRDS", "Database Instance", "APS1-HeavyUsage:db.r7g.large", "RDS reserved instance fee", fee)
		r.PricingTerm = "Reserved"
		r.ReservationReservationARN = acc.riARN
		r.ReservationUnusedAmortizedUpfrontFeeForBillingPer = &unusedUpfront
		r.ReservationUnusedRecurringFee = &unusedRecurring
		if err := emit(r); err != nil {
			return err
		}
	}
	taxType := "VAT"
	tax := monthly("Tax", "AWSTax", "Tax", "Tax", "tax", 50+500*rng.Float64())
	tax.LineItemTaxType = &taxType
	if err := emit(tax); err != nil {
		return err
	}
	if rng.Float64() < 0.1 {
		if err := emit(monthly("Credit", "AmazonEC2", "Credit", "Credit", "promotional credit", -(20 + 100*rng.Float64()))); err != nil {
			return err
		}
	}
	return nil
}
