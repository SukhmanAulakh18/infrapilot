// Package policy is the policy-as-code engine (spec section 5). Rules are
// small pure functions. Every denial carries a machine-readable code, a
// message and a human fix suggestion. Deny by default: unknown resource
// types and unknown tiers are rejected.
package policy

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
)

type Env string

const (
	Dev  Env = "dev"
	Prod Env = "prod"
)

type ResourceType string

const (
	Kafka ResourceType = "kafka_topic"
	ES    ResourceType = "es_index"
	Redis ResourceType = "redis_namespace"
	// Kubernetes is a namespace with a resource quota, default limits, network isolation and a
	// role binding for the team. Its size is a ceiling the cluster enforces, not a reservation.
	Kubernetes ResourceType = "k8s_namespace"
)

// Tier caps. Config, not code, in production; kept here for the prototype.
type Tier struct {
	Name             string
	MaxPartitions    int
	MaxRetentionDays int
	MaxRedisMemoryGB float64
	// Kubernetes caps per namespace. Zero means the tier is not offered Kubernetes namespaces.
	MaxK8sCPU      float64
	MaxK8sMemoryGB float64
	MaxK8sPods     int
}

var Tiers = map[string]Tier{
	"A": {Name: "A", MaxPartitions: 48, MaxRetentionDays: 90, MaxRedisMemoryGB: 32, MaxK8sCPU: 32, MaxK8sMemoryGB: 128, MaxK8sPods: 200},
	"B": {Name: "B", MaxPartitions: 12, MaxRetentionDays: 30, MaxRedisMemoryGB: 8, MaxK8sCPU: 8, MaxK8sMemoryGB: 32, MaxK8sPods: 50},
}

// Request is the typed spec being checked. Only fields for its Type are used.
type Request struct {
	Type   ResourceType `json:"type"`
	Tenant string       `json:"tenant"`
	Env    Env          `json:"env"`
	Tier   string       `json:"-"`    // set by the server from the tenant record, never by the client
	Name   string       `json:"name"` // full name as requested

	// Kafka
	Partitions        int    `json:"partitions,omitempty"`
	ReplicationFactor int    `json:"replication_factor,omitempty"`
	MinISR            int    `json:"min_isr,omitempty"`
	RetentionDays     int    `json:"retention_days,omitempty"`
	CleanupPolicy     string `json:"cleanup_policy,omitempty"`
	// Expected sustained write rate; drives the storage and cost estimate.
	ExpectedMBps float64 `json:"expected_mbps,omitempty"`

	// Elasticsearch
	ShardSizeGB float64 `json:"shard_size_gb,omitempty"`
	Replicas    int     `json:"replicas,omitempty"`
	ILMPolicy   string  `json:"ilm_policy,omitempty"`
	// Expected primary data volume; replicas are added on top.
	ExpectedStorageGB float64  `json:"expected_storage_gb,omitempty"`
	AccessRoles       []string `json:"access_roles,omitempty"` // index patterns the generated role would cover

	// Redis
	MaxMemoryGB    float64  `json:"max_memory_gb,omitempty"`
	EvictionPolicy string   `json:"eviction_policy,omitempty"`
	Commands       []string `json:"commands,omitempty"` // commands/categories requested for the ACL user

	// Kubernetes namespace quota
	CPUCores float64 `json:"cpu_cores,omitempty"`
	MemoryGB float64 `json:"memory_gb,omitempty"`
	MaxPods  int     `json:"max_pods,omitempty"`

	Operation string `json:"operation,omitempty"` // empty = create/update; "delete_cluster" etc. are forbidden
}

type Violation struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Fix     string `json:"fix"`
}

type Decision struct {
	Allowed    bool        `json:"allowed"`
	Violations []Violation `json:"violations,omitempty"`
}

type Rule func(Request, Tier) []Violation

// Evaluate runs every rule for the request type. Anything not explicitly
// recognised is denied.
func Evaluate(r Request) Decision { return EvaluateWith(r, Tiers) }

// EvaluateWith is Evaluate against an operator-supplied tier table.
func EvaluateWith(r Request, tiers map[string]Tier) Decision {
	tier, ok := tiers[r.Tier]
	if !ok {
		return deny(Violation{"unknown_tier", fmt.Sprintf("tier %q is not defined", r.Tier), "use one of the configured tiers: " + tierNames(tiers)})
	}
	var rules []Rule
	switch r.Type {
	case Kafka:
		rules = []Rule{forbiddenOps, nonNegative, kafkaNaming, kafkaShape, kafkaDurability, kafkaLimits, kafkaCleanup}
	case ES:
		rules = []Rule{forbiddenOps, nonNegative, esNaming, esSizing, esAccess}
	case Redis:
		rules = []Rule{forbiddenOps, nonNegative, redisNaming, redisMemory, redisCommands}
	case Kubernetes:
		rules = []Rule{forbiddenOps, nonNegative, k8sNaming, k8sSizing}
	default:
		return deny(Violation{"unknown_type", fmt.Sprintf("resource type %q is not supported", r.Type), "use kafka_topic, es_index, redis_namespace or k8s_namespace"})
	}
	var vs []Violation
	for _, rule := range rules {
		vs = append(vs, rule(r, tier)...)
	}
	if len(vs) > 0 {
		return Decision{Violations: vs}
	}
	return Decision{Allowed: true}
}

func tierNames(m map[string]Tier) string {
	ns := make([]string, 0, len(m))
	for n := range m {
		ns = append(ns, n)
	}
	sort.Strings(ns)
	return strings.Join(ns, ", ")
}

func deny(v Violation) Decision { return Decision{Violations: []Violation{v}} }

var forbidden = map[string]bool{"delete_cluster": true, "drop_all": true, "flushall": true}

func forbiddenOps(r Request, _ Tier) []Violation {
	if forbidden[strings.ToLower(r.Operation)] {
		return []Violation{{"forbidden_operation", fmt.Sprintf("operation %q is never allowed", r.Operation), "contact the platform team; this cannot be self-served"}}
	}
	return nil
}

// MaxQuantity is the largest size, rate or replica count a request may state. It
// keeps cost and capacity sums finite (and so encodable) whatever is submitted.
const MaxQuantity = 1_000_000

// Longest names the systems accept: Kafka topics 249 characters, Elasticsearch
// index names 255 bytes (200 here, leaving room for the template name), Redis
// key prefixes 256 (a sane bound; Redis itself allows far more).
const (
	maxKafkaName = 249
	maxESName    = 200
	maxRedisName = 256
)

func tooLong(code, name string, max int) []Violation {
	return []Violation{{code, fmt.Sprintf("name is %d characters, the limit is %d", len(name), max), fmt.Sprintf("use at most %d characters", max)}}
}

// nonNegative refuses sizes below zero. Capacity, quota and cost add every open
// request's footprint, so one request with a negative size would subtract from
// the totals and let others over-subscribe the cluster.
func nonNegative(r Request, _ Tier) []Violation {
	var vs []Violation
	for _, f := range []struct {
		name string
		v    float64
	}{{"expected_mbps", r.ExpectedMBps}, {"expected_storage_gb", r.ExpectedStorageGB}, {"replicas", float64(r.Replicas)}, {"max_memory_gb", r.MaxMemoryGB}, {"cpu_cores", r.CPUCores}, {"memory_gb", r.MemoryGB}, {"max_pods", float64(r.MaxPods)}} {
		if f.v < 0 || math.IsNaN(f.v) || math.IsInf(f.v, 0) {
			vs = append(vs, Violation{"invalid_number", fmt.Sprintf("%s must be zero or more, got %v", f.name, f.v), "use a non-negative number"})
		} else if f.v > MaxQuantity {
			vs = append(vs, Violation{"number_too_large", fmt.Sprintf("%s %v is above the largest accepted value, %d", f.name, f.v, MaxQuantity), "use a realistic number"})
		}
	}
	return vs
}

// ---- Kafka -------------------------------------------------------------

// <tenant>.<domain>.<name>, lowercase, digits, dash.
var segment = `[a-z0-9][a-z0-9-]*`

func kafkaNaming(r Request, _ Tier) []Violation {
	re := regexp.MustCompile("^" + regexp.QuoteMeta(r.Tenant) + `\.` + segment + `\.` + segment + "$")
	if len(r.Name) > maxKafkaName {
		return tooLong("kafka_name_length", r.Name, maxKafkaName)
	}
	if r.Tenant == "" || !re.MatchString(r.Name) {
		return []Violation{{"kafka_naming", fmt.Sprintf("topic %q must match <tenant>.<domain>.<name>", r.Name), fmt.Sprintf("rename to %s.<domain>.<name>", r.Tenant)}}
	}
	return nil
}

// kafkaShape: the broker rejects a replication factor below 1 and a min.insync.replicas
// outside 1..replication factor, in every environment, so the request would only
// fail later in the reconciler.
func kafkaShape(r Request, _ Tier) []Violation {
	var vs []Violation
	if r.ReplicationFactor < 1 {
		vs = append(vs, Violation{"kafka_replication", fmt.Sprintf("replication factor %d is below 1", r.ReplicationFactor), "set replication factor to at least 1"})
	} else if r.MinISR < 1 || r.MinISR > r.ReplicationFactor {
		vs = append(vs, Violation{"kafka_min_isr", fmt.Sprintf("min.insync.replicas %d must be between 1 and the replication factor (%d)", r.MinISR, r.ReplicationFactor), "set min.insync.replicas between 1 and the replication factor"})
	}
	return vs
}

func kafkaDurability(r Request, _ Tier) []Violation {
	if r.Env != Prod {
		return nil
	}
	var vs []Violation
	if r.ReplicationFactor < 3 {
		vs = append(vs, Violation{"kafka_replication", fmt.Sprintf("prod replication factor is %d, minimum is 3", r.ReplicationFactor), "set replication factor to 3"})
	}
	if r.MinISR < 2 {
		vs = append(vs, Violation{"kafka_min_isr", fmt.Sprintf("prod min.insync.replicas is %d, minimum is 2", r.MinISR), "set min.insync.replicas to 2"})
	}
	return vs
}

func kafkaLimits(r Request, t Tier) []Violation {
	var vs []Violation
	if r.Partitions < 1 {
		vs = append(vs, Violation{"kafka_partitions", "partitions must be at least 1", "request at least 1 partition"})
	}
	if r.Partitions > t.MaxPartitions {
		vs = append(vs, Violation{"kafka_partitions", fmt.Sprintf("%d partitions exceeds tier %s limit of %d", r.Partitions, t.Name, t.MaxPartitions), fmt.Sprintf("reduce partitions to %d or request a higher tier", t.MaxPartitions)})
	}
	if r.RetentionDays < 1 || r.RetentionDays > t.MaxRetentionDays {
		vs = append(vs, Violation{"kafka_retention", fmt.Sprintf("retention %d days is outside 1..%d for tier %s", r.RetentionDays, t.MaxRetentionDays, t.Name), fmt.Sprintf("use at most %d days", t.MaxRetentionDays)})
	}
	return vs
}

func kafkaCleanup(r Request, _ Tier) []Violation {
	switch r.CleanupPolicy {
	case "delete", "compact", "compact,delete":
		return nil
	}
	return []Violation{{"kafka_cleanup", fmt.Sprintf("cleanup.policy %q is not allowed", r.CleanupPolicy), "use delete, compact or compact,delete"}}
}

// ---- Tenant IDs --------------------------------------------------------

var tenantID = regexp.MustCompile(`^[a-z0-9]{1,32}$`)

// ValidTenantID reports whether id may be a tenant. Only lowercase letters and
// digits are allowed, never "-", "." or ":". Those are the separators in Kafka,
// Elasticsearch and Redis names, so no tenant's prefix can match another's:
// with tenants "acme" and "acme-eu", "acme-*" would cover "acme-eu-orders".
func ValidTenantID(id string) error {
	if !tenantID.MatchString(id) {
		return fmt.Errorf("tenant id %q must be 1-32 lowercase letters or digits", id)
	}
	return nil
}

// ---- Elasticsearch -----------------------------------------------------

func esNaming(r Request, _ Tier) []Violation {
	re := regexp.MustCompile("^" + regexp.QuoteMeta(r.Tenant) + `-` + segment + "$")
	if len(r.Name) > maxESName {
		return tooLong("es_name_length", r.Name, maxESName)
	}
	if r.Tenant == "" || !re.MatchString(r.Name) {
		return []Violation{{"es_naming", fmt.Sprintf("index %q must match <tenant>-<name>", r.Name), fmt.Sprintf("rename to %s-<name>", r.Tenant)}}
	}
	return nil
}

func esSizing(r Request, _ Tier) []Violation {
	var vs []Violation
	if r.ShardSizeGB < 10 || r.ShardSizeGB > 50 {
		vs = append(vs, Violation{"es_shard_size", fmt.Sprintf("target shard size %.1f GB is outside 10-50 GB", r.ShardSizeGB), "size shards between 10 and 50 GB"})
	}
	if r.Env == Prod && r.Replicas < 1 {
		vs = append(vs, Violation{"es_replicas", "prod needs at least 1 replica", "set replicas to 1 or more"})
	}
	if r.ILMPolicy == "" {
		vs = append(vs, Violation{"es_ilm", "an ILM policy is required", "attach an ILM policy for rollover and retention"})
	}
	return vs
}

func esAccess(r Request, _ Tier) []Violation {
	prefix := r.Tenant + "-"
	// Exactly one pattern: "<tenant>-*" or "<tenant>-<name>[*]". Commas,
	// spaces, slashes, newlines and mid-pattern wildcards are all rejected.
	ok := regexp.MustCompile("^" + regexp.QuoteMeta(prefix) + `(\*|[a-z0-9][a-z0-9._-]*\*?)$`)
	var vs []Violation
	for _, p := range r.AccessRoles {
		if r.Tenant == "" || !ok.MatchString(p) {
			vs = append(vs, Violation{"es_access_scope", fmt.Sprintf("access pattern %q is not limited to %s*", p, prefix), fmt.Sprintf("restrict access to %s*", prefix)})
		}
	}
	return vs
}

// ---- Redis -------------------------------------------------------------

func redisNaming(r Request, _ Tier) []Violation {
	if len(r.Name) > maxRedisName {
		return tooLong("redis_name_length", r.Name, maxRedisName)
	}
	if r.Tenant == "" || !strings.HasPrefix(r.Name, r.Tenant+":") {
		return []Violation{{"redis_naming", fmt.Sprintf("key prefix %q must start with %s:", r.Name, r.Tenant), fmt.Sprintf("use the prefix %s:", r.Tenant)}}
	}
	// What follows the prefix is a key prefix, not text: letters, digits and . _ : - only,
	// with at most one trailing *. Spaces, newlines and glob characters would let a name
	// carry a sentence (aimed at a person or an AI agent reading it) or match keys outside
	// the team's own, once Redis ACLs are generated from it.
	if !redisSuffix.MatchString(r.Name[len(r.Tenant)+1:]) {
		return []Violation{{"redis_name_chars", fmt.Sprintf("key prefix %q has characters other than letters, digits and . _ : -", clipName(r.Name)), fmt.Sprintf("use only letters, digits and . _ : - after %s:, optionally ending in *", r.Tenant)}}
	}
	return nil
}

var redisSuffix = regexp.MustCompile(`^(\*|[A-Za-z0-9._-][A-Za-z0-9._:-]*\*?)$`)

// clipName keeps a refused name short enough to put in an error message.
func clipName(s string) string {
	if r := []rune(s); len(r) > 60 {
		return string(r[:60]) + "..."
	}
	return s
}

var evictionAllow = map[string]bool{"allkeys-lru": true, "volatile-lru": true, "allkeys-lfu": true, "volatile-ttl": true}

func redisMemory(r Request, t Tier) []Violation {
	var vs []Violation
	if r.MaxMemoryGB <= 0 {
		vs = append(vs, Violation{"redis_maxmemory", "maxmemory is required", "set maxmemory in GB"})
	} else if r.MaxMemoryGB > t.MaxRedisMemoryGB {
		vs = append(vs, Violation{"redis_maxmemory", fmt.Sprintf("%.1f GB exceeds tier %s limit of %.1f GB", r.MaxMemoryGB, t.Name, t.MaxRedisMemoryGB), fmt.Sprintf("reduce to %.1f GB or request a higher tier", t.MaxRedisMemoryGB)})
	}
	if !evictionAllow[r.EvictionPolicy] {
		vs = append(vs, Violation{"redis_eviction", fmt.Sprintf("eviction policy %q is not in the allowlist", r.EvictionPolicy), "use allkeys-lru, volatile-lru, allkeys-lfu or volatile-ttl"})
	}
	return vs
}

var dangerous = map[string]bool{"flushall": true, "flushdb": true, "keys": true, "config": true, "debug": true, "shutdown": true, "@dangerous": true, "@admin": true}

func redisCommands(r Request, _ Tier) []Violation {
	var vs []Violation
	for _, c := range r.Commands {
		if dangerous[strings.ToLower(strings.TrimPrefix(c, "+"))] {
			vs = append(vs, Violation{"redis_dangerous_command", fmt.Sprintf("command %q can never be granted", c), "remove it; the platform always grants -@dangerous"})
		}
	}
	return vs
}

// ---- Kubernetes --------------------------------------------------------

const maxK8sName = 63 // a namespace is a DNS label

var k8sLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// k8sNaming keeps a team inside its own prefix and out of the cluster's own namespaces.
// The tenant id is lowercase letters and digits, so "<tenant>-" cannot be "kube-" unless
// a tenant is called "kube", which is refused outright.
func k8sNaming(r Request, _ Tier) []Violation {
	switch {
	case len(r.Name) > maxK8sName:
		return tooLong("k8s_name_length", r.Name, maxK8sName)
	case r.Tenant == "" || !strings.HasPrefix(r.Name, r.Tenant+"-") || len(r.Name) == len(r.Tenant)+1:
		return []Violation{{"k8s_naming", fmt.Sprintf("namespace %q must start with %s- and have a name after it", clipName(r.Name), r.Tenant), fmt.Sprintf("use a name such as %s-payments", r.Tenant)}}
	case !k8sLabel.MatchString(r.Name):
		return []Violation{{"k8s_name_chars", fmt.Sprintf("namespace %q must be lowercase letters, digits and - only, starting and ending with a letter or digit", clipName(r.Name)), "use lowercase letters, digits and -"}}
	case r.Tenant == "kube" || strings.HasPrefix(r.Name, "kube-"):
		return []Violation{{"k8s_reserved", fmt.Sprintf("namespace %q is in the range Kubernetes keeps for itself", clipName(r.Name)), "choose another name"}}
	}
	return nil
}

func k8sSizing(r Request, t Tier) []Violation {
	if t.MaxK8sCPU <= 0 || t.MaxK8sMemoryGB <= 0 || t.MaxK8sPods <= 0 {
		return []Violation{{"k8s_not_offered", fmt.Sprintf("tier %s is not offered Kubernetes namespaces", t.Name), "ask the platform team for a tier that includes them"}}
	}
	var vs []Violation
	if r.CPUCores <= 0 {
		vs = append(vs, Violation{"k8s_cpu", "cpu_cores is required", "set the CPU quota in cores, for example 2"})
	} else if r.CPUCores > t.MaxK8sCPU {
		vs = append(vs, Violation{"k8s_cpu", fmt.Sprintf("%.1f cores exceeds tier %s limit of %.1f cores", r.CPUCores, t.Name, t.MaxK8sCPU), fmt.Sprintf("reduce to %.1f cores or request a higher tier", t.MaxK8sCPU)})
	}
	if r.MemoryGB <= 0 {
		vs = append(vs, Violation{"k8s_memory", "memory_gb is required", "set the memory quota in GB, for example 4"})
	} else if r.MemoryGB > t.MaxK8sMemoryGB {
		vs = append(vs, Violation{"k8s_memory", fmt.Sprintf("%.1f GB exceeds tier %s limit of %.1f GB", r.MemoryGB, t.Name, t.MaxK8sMemoryGB), fmt.Sprintf("reduce to %.1f GB or request a higher tier", t.MaxK8sMemoryGB)})
	}
	if r.MaxPods <= 0 {
		vs = append(vs, Violation{"k8s_pods", "max_pods is required", "set the most pods the namespace may run, for example 20"})
	} else if r.MaxPods > t.MaxK8sPods {
		vs = append(vs, Violation{"k8s_pods", fmt.Sprintf("%d pods exceeds tier %s limit of %d", r.MaxPods, t.Name, t.MaxK8sPods), fmt.Sprintf("reduce to %d pods or request a higher tier", t.MaxK8sPods)})
	}
	return vs
}
