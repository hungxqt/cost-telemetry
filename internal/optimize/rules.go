// Package optimize turns optimization recommendations into findings with
// evidence, routes them to resource owners and tracks the actions that
// follow (F08–F11).
//
//   - Recommendations come from AWS Cost Optimization Hub (which also
//     carries Compute Optimizer), Azure Advisor and Google Cloud
//     Recommender, read with the source's read-only access.
//   - Each finding of a resource is checked against CloudWatch utilization
//     read through a read-only role in the workload account; the exact
//     queries and statistics are stored as evidence.
//   - A resource with several recommendations contributes only its largest
//     saving, so totals never count a saving twice.
//   - Owners accept, reject or ask for a time-limited exception. Accepted
//     findings become actions that need maker-checker approval and are
//     handed off to the customer's change process. Nothing here changes a
//     customer resource.
package optimize

import (
	"sort"
	"strings"

	"github.com/hungxqt/cost-telemetry/internal/platform/money"
)

// Categories of findings.
const (
	CategoryResource   = "resource"
	CategoryCommitment = "commitment"
)

// CategoryOf classifies a recommendation: purchases of Savings Plans or
// reservations are commitments; everything else changes a resource.
func CategoryOf(actionType, resourceType string) string {
	if strings.HasPrefix(actionType, "Purchase") || strings.HasSuffix(resourceType, "SavingsPlans") ||
		strings.HasSuffix(resourceType, "ReservedInstances") || strings.HasSuffix(resourceType, "ReservedCapacity") {
		return CategoryCommitment
	}
	return CategoryResource
}

// Candidate is a recommendation considered for counting.
type Candidate struct {
	ID               string
	ResourceKey      string
	RecommendationID string
	Savings          money.Decimal
}

// Counted returns the IDs of the candidates whose savings count: for each
// resource key, the one with the largest saving (ties go to the smallest
// recommendation ID, so the choice is stable).
func Counted(cands []Candidate) map[string]bool {
	best := map[string]Candidate{}
	for _, c := range cands {
		b, ok := best[c.ResourceKey]
		switch {
		case !ok:
			best[c.ResourceKey] = c
		case c.Savings.Cmp(b.Savings) > 0, c.Savings.Cmp(b.Savings) == 0 && c.RecommendationID < b.RecommendationID:
			best[c.ResourceKey] = c
		}
	}
	out := make(map[string]bool, len(best))
	for _, c := range best {
		out[c.ID] = true
	}
	return out
}

// Utilization classes.
const (
	Idle          = "idle"
	Underutilized = "underutilized"
	Active        = "active"
	Unknown       = "unknown"
)

// Verification results.
const (
	Confirmed    = "confirmed"
	Contradicted = "contradicted"
	Unverified   = "unverified"
)

// Stats summarizes one CloudWatch metric over the lookback, from daily points.
type Stats struct {
	Points int
	Avg    money.Decimal // mean of the daily values
	Max    money.Decimal // largest daily value
	Sum    money.Decimal
}

// MinDays of metric data needed before a resource is classified.
const MinDays = 7

var (
	five   = money.FromInt(5)
	twenty = money.FromInt(20)
	sixty  = money.FromInt(60)
)

// Classify derives the utilization class of a resource from its metrics,
// keyed by "<metric>:<stat>" as in Queries.
func Classify(resourceType string, m map[string]Stats) string {
	enough := func(keys ...string) bool {
		for _, k := range keys {
			if m[k].Points < MinDays {
				return false
			}
		}
		return true
	}
	switch resourceType {
	case "Ec2Instance":
		if !enough("CPUUtilization:Maximum", "CPUUtilization:Average") {
			return Unknown
		}
		switch {
		case m["CPUUtilization:Maximum"].Max.Cmp(five) < 0:
			return Idle
		case m["CPUUtilization:Average"].Avg.Cmp(twenty) < 0 && m["CPUUtilization:Maximum"].Max.Cmp(sixty) < 0:
			return Underutilized
		default:
			return Active
		}
	case "RdsDbInstance":
		if !enough("DatabaseConnections:Maximum", "CPUUtilization:Average") {
			return Unknown
		}
		switch {
		case m["DatabaseConnections:Maximum"].Max.IsZero():
			return Idle
		case m["CPUUtilization:Average"].Avg.Cmp(twenty) < 0:
			return Underutilized
		default:
			return Active
		}
	case "EbsVolume":
		if !enough("VolumeReadOps:Sum", "VolumeWriteOps:Sum") {
			return Unknown
		}
		if m["VolumeReadOps:Sum"].Sum.IsZero() && m["VolumeWriteOps:Sum"].Sum.IsZero() {
			return Idle
		}
		return Active
	case "LambdaFunction":
		if !enough("Invocations:Sum") {
			return Unknown
		}
		if m["Invocations:Sum"].Sum.IsZero() {
			return Idle
		}
		return Active
	case AzureVirtualMachine, GCPInstance:
		// Azure Monitor "Percentage CPU" and Cloud Monitoring CPU utilization
		// (converted to percent by the reader), with the EC2 thresholds.
		if !enough("CPUPercent:Maximum", "CPUPercent:Average") {
			return Unknown
		}
		switch {
		case m["CPUPercent:Maximum"].Max.Cmp(five) < 0:
			return Idle
		case m["CPUPercent:Average"].Avg.Cmp(twenty) < 0 && m["CPUPercent:Maximum"].Max.Cmp(sixty) < 0:
			return Underutilized
		default:
			return Active
		}
	default:
		return Unknown
	}
}

// Resource types of Azure and Google Cloud findings with utilization rules.
const (
	AzureVirtualMachine = "Microsoft.Compute/virtualMachines"
	GCPInstance         = "compute.googleapis.com/Instance"
)

// Verify compares a recommended action with the observed utilization.
func Verify(actionType, class string) string {
	if class == Unknown {
		return Unverified
	}
	switch actionType {
	case "Stop", "Delete":
		if class == Idle {
			return Confirmed
		}
		return Contradicted
	case "Rightsize":
		if class == Active {
			return Contradicted
		}
		return Confirmed
	default: // Graviton, upgrades: utilization says nothing about them
		return Unverified
	}
}

// Risk of an action derived from the recommendation.
func Risk(rollbackPossible, restartNeeded bool) string {
	switch {
	case !rollbackPossible:
		return "high"
	case restartNeeded:
		return "medium"
	default:
		return "low"
	}
}

// Query is one CloudWatch metric of a resource.
type Query struct {
	Namespace  string            `json:"namespace"`
	Metric     string            `json:"metric"`
	Stat       string            `json:"stat"`
	Dimensions map[string]string `json:"dimensions"`
}

// Key identifies the query's statistics in Classify.
func (q Query) Key() string { return q.Metric + ":" + q.Stat }

// lastSegment returns what follows the last sep of s.
func lastSegment(s, sep string) string {
	if i := strings.LastIndex(s, sep); i >= 0 {
		return s[i+len(sep):]
	}
	return s
}

// Queries returns the CloudWatch metrics that show whether a resource is
// used, or nil for resource types without utilization rules.
func Queries(resourceType, resourceID, resourceARN string) []Query {
	switch resourceType {
	case "Ec2Instance":
		d := map[string]string{"InstanceId": lastSegment(resourceID, "/")}
		return []Query{
			{Namespace: "AWS/EC2", Metric: "CPUUtilization", Stat: "Average", Dimensions: d},
			{Namespace: "AWS/EC2", Metric: "CPUUtilization", Stat: "Maximum", Dimensions: d},
		}
	case "RdsDbInstance":
		name := lastSegment(resourceARN, ":db:")
		if name == resourceARN || name == "" {
			name = resourceID
		}
		d := map[string]string{"DBInstanceIdentifier": name}
		return []Query{
			{Namespace: "AWS/RDS", Metric: "DatabaseConnections", Stat: "Maximum", Dimensions: d},
			{Namespace: "AWS/RDS", Metric: "CPUUtilization", Stat: "Average", Dimensions: d},
		}
	case "EbsVolume":
		d := map[string]string{"VolumeId": lastSegment(resourceID, "/")}
		return []Query{
			{Namespace: "AWS/EBS", Metric: "VolumeReadOps", Stat: "Sum", Dimensions: d},
			{Namespace: "AWS/EBS", Metric: "VolumeWriteOps", Stat: "Sum", Dimensions: d},
		}
	case "LambdaFunction":
		name := lastSegment(resourceARN, ":function:")
		if i := strings.Index(name, ":"); i >= 0 {
			name = name[:i] // drop a version or alias
		}
		if name == "" || name == resourceARN {
			name = resourceID
		}
		return []Query{{Namespace: "AWS/Lambda", Metric: "Invocations", Stat: "Sum", Dimensions: map[string]string{"FunctionName": name}}}
	default:
		return nil
	}
}

// Summarize computes the statistics of daily values.
func Summarize(values []money.Decimal) Stats {
	s := Stats{Points: len(values)}
	for i, v := range values {
		s.Sum = s.Sum.Add(v)
		if i == 0 || v.Cmp(s.Max) > 0 {
			s.Max = v
		}
	}
	if s.Points > 0 {
		s.Avg, _ = s.Sum.Div(money.FromInt(int64(s.Points)), 4, money.HalfEven)
	}
	return s
}

// csvSafe prevents spreadsheet formula injection in exported cells.
func csvSafe(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

// sortedKeys returns the keys of m in order.
func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
