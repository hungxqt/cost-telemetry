package playbook

import (
	"slices"
	"strings"
	"time"
)

// Target is the one resource a plan changes.
type Target struct {
	Provider     string `json:"provider"`
	AccountID    string `json:"account_id"`
	Region       string `json:"region"`
	ResourceType string `json:"resource_type"`
	ResourceID   string `json:"resource_id"`
	ResourceARN  string `json:"resource_arn,omitempty"`
	// Hints are parameter values the inspector needs beyond the resource
	// itself, for example the instance type a rightsizing moves to.
	Hints map[string]string `json:"hints,omitempty"`
}

// Name returns the last segment of the resource ID: the volume, instance or
// database identifier without a path.
func (t Target) Name() string {
	id := t.ResourceID
	if i := strings.LastIndexAny(id, "/:"); i >= 0 && i < len(id)-1 {
		return id[i+1:]
	}
	return id
}

// Key identifies the resource for locking: account, region and resource.
func (t Target) Key() string { return t.AccountID + "/" + t.Region + "/" + t.ResourceID }

// Relation kinds.
const (
	RelScalingGroup         = "scaling_group"          // the resource is managed by a scaling group
	RelAttachedScalingGroup = "attached_scaling_group" // the resource is attached to an instance of a scaling group
	RelCluster              = "cluster"                // Kubernetes, EMR, Elastic Beanstalk...
	RelLoadBalancer         = "load_balancer"          // registered as a load balancer target
	RelIaCStack             = "iac_stack"              // created by an infrastructure-as-code stack
	RelAttachedTo           = "attached_to"            // the instance a volume is attached to
	RelReplica              = "replica"                // read replicas of a database
)

// Relation is a dependency of the resource that a change may break.
type Relation struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Detail string `json:"detail,omitempty"`
}

// Facts is the state of a resource as an inspector read it, in a form that
// does not depend on the provider. Attribute names are lower case with dots
// (volume.type, instance.type); values are text.
type Facts struct {
	Exists       bool              `json:"exists"`
	Provider     string            `json:"provider"`
	AccountID    string            `json:"account_id"`
	Region       string            `json:"region"`
	ResourceType string            `json:"resource_type"`
	ResourceID   string            `json:"resource_id"`
	State        string            `json:"state"`
	Tags         map[string]string `json:"tags"`
	Attrs        map[string]string `json:"attrs"`
	Relations    []Relation        `json:"relations"`
	// Unknown lists what could not be read (a missing permission, a bound
	// that was exceeded), by relation kind or attribute. A check that
	// depends on it reports unknown instead of pass.
	Unknown    []string  `json:"unknown"`
	ObservedAt time.Time `json:"observed_at"`
}

// Attr returns an attribute. "state" and "exists" are always known.
func (f Facts) Attr(name string) (string, bool) {
	switch name {
	case "state":
		return f.State, true
	case "exists":
		if f.Exists {
			return "true", true
		}
		return "false", true
	}
	v, ok := f.Attrs[name]
	return v, ok
}

// Related returns the relations of a kind.
func (f Facts) Related(kind string) []Relation {
	var out []Relation
	for _, r := range f.Relations {
		if r.Kind == kind {
			out = append(out, r)
		}
	}
	return out
}

// Unread reports whether what was not read.
func (f Facts) Unread(what string) bool { return slices.Contains(f.Unknown, what) }

// Tag returns the value of a tag. Tag keys are case-insensitive in Azure and
// case-sensitive in AWS and Google Cloud.
func (f Facts) Tag(key string) (string, bool) {
	if v, ok := f.Tags[key]; ok {
		return v, true
	}
	if f.Provider != "azure" {
		return "", false
	}
	for k, v := range f.Tags {
		if strings.EqualFold(k, key) {
			return v, true
		}
	}
	return "", false
}

// TagMatch selects resources by a tag: the key alone, or the key with one value.
type TagMatch struct {
	Key   string `json:"key"`
	Value string `json:"value,omitempty"`
}

// Matches reports whether the resource carries the tag.
func (m TagMatch) Matches(f Facts) bool {
	v, ok := f.Tag(m.Key)
	return ok && (m.Value == "" || v == m.Value)
}

// Excluded returns the first exclusion tag the resource carries.
func Excluded(tags []TagMatch, f Facts) (TagMatch, bool) {
	for _, m := range tags {
		if m.Matches(f) {
			return m, true
		}
	}
	return TagMatch{}, false
}

// IaCManaged reports what marks the resource as managed by infrastructure
// as code: a stack relation the inspector found, or one of the tag keys the
// tenant declared. Terraform leaves no tag of its own, so resources without
// a declared tag are not detected.
func IaCManaged(tagKeys []string, f Facts) (string, bool) {
	if r := f.Related(RelIaCStack); len(r) > 0 {
		return r[0].ID, true
	}
	for _, k := range tagKeys {
		if v, ok := f.Tag(k); ok {
			return k + "=" + v, true
		}
	}
	return "", false
}

// Environment returns the value of the environment tag, lower case.
func Environment(tagKey string, f Facts) (string, bool) {
	if tagKey == "" {
		return "", false
	}
	v, ok := f.Tag(tagKey)
	return strings.ToLower(strings.TrimSpace(v)), ok && strings.TrimSpace(v) != ""
}
