package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

// Brief is what a person needs in front of them to approve or decline one request: the facts
// (always computed by the platform, never by a model), anything that deserves a second look,
// and the platform's own current verdict. A model may later write these up in plain words, but
// it only ever sees this structure, so it cannot add a fact.
type Brief struct {
	ID       string   `json:"id"`
	Status   Status   `json:"status"`
	Headline string   `json:"headline"`
	Facts    []string `json:"facts"`
	Flags    []string `json:"flags"`
	// Plan is the platform's verdict now, judged as if this request were not yet reserved. Only
	// for a request that is still waiting; empty for the others.
	Plan *Plan `json:"plan,omitempty"`
}

// Brief builds the brief for one request. The caller needs the same access as for Status.
func (s *Service) Brief(ctx context.Context, p rbac.Principal, id string) (*Brief, error) {
	r, err := s.Status(ctx, p, id)
	if err != nil {
		return nil, err
	}
	b := &Brief{ID: r.ID, Status: r.Status, Facts: []string{}, Flags: []string{}}
	spec := r.Spec
	b.Headline = fmt.Sprintf("%s %s %q for team %s, requested by %s", spec.Env, kindName(spec.Type), spec.Name, r.Tenant, r.Requester)
	b.Facts = append(b.Facts, fmt.Sprintf("Approvals: %d of %d so far; the approval window closes %s.", len(r.Approvers), r.Needed, r.Expires.UTC().Format("2006-01-02 15:04 UTC")))
	if r.RetireOf != "" {
		b.Headline = fmt.Sprintf("RETIRE the %s %s %q for team %s, requested by %s", spec.Env, kindName(spec.Type), spec.Name, r.Tenant, r.Requester)
		eff, leaves, irr := retireEffect(spec)
		b.Facts = append(b.Facts, eff)
		if leaves != "" {
			b.Facts = append(b.Facts, leaves)
		}
		if kind, gb, _ := footprint(spec); kind != "" {
			b.Facts = append(b.Facts, fmt.Sprintf("Frees %.1f GB of the team's %s quota and %.1f GB of the shared pool; showback saving $%.2f a month.", gb, poolName(string(kind)), gb, costFor(spec, kind, gb, s.lim.CostPrices()).Total))
		}
		if r.Status == PendingApproval {
			if irr {
				b.Flags = append(b.Flags, "This cannot be undone: the data in the resource is deleted.")
			}
			if spec.Env == policy.Prod {
				b.Flags = append(b.Flags, "Production: two different people must approve, and neither can be the requester.")
			}
		} else {
			b.Facts = append(b.Facts, fmt.Sprintf("Status is %s, so nothing is waiting on an approver.", r.Status))
		}
		return b, nil
	}
	if r.Status != PendingApproval {
		b.Facts = append(b.Facts, fmt.Sprintf("Status is %s, so nothing is waiting on an approver.", r.Status))
		return b, nil
	}
	if spec.Env == policy.Prod {
		b.Flags = append(b.Flags, "Production: two different people must approve, and neither can be the requester.")
	}
	spec.Tier, _, _ = s.store.TierOf(ctx, r.Tenant)
	pl, err := s.evaluateExcluding(ctx, spec, r.ID)
	if err != nil {
		return nil, err
	}
	b.Plan = &pl
	if !pl.Decision.Allowed {
		for _, v := range pl.Decision.Violations {
			b.Flags = append(b.Flags, fmt.Sprintf("Would be refused if submitted now (%s): %s", v.Code, v.Message))
		}
	}
	if c := pl.Capacity; c != nil {
		b.Facts = append(b.Facts, fmt.Sprintf("Size: %.1f GB in the shared %s pool.", c.RequestGB, poolName(c.Resource)))
		if c.QuotaGB > 0 {
			after := c.TenantUsedGB + c.RequestGB
			b.Facts = append(b.Facts, fmt.Sprintf("Team quota: %.1f of %.0f GB used by others; this request would bring it to %.1f GB (%.0f%%).", c.TenantUsedGB, c.QuotaGB, after, 100*after/c.QuotaGB))
			if after/c.QuotaGB >= 0.8 {
				b.Flags = append(b.Flags, fmt.Sprintf("Uses %.0f%% of the team's quota once approved.", 100*after/c.QuotaGB))
			}
			if c.RequestGB >= 0.25*c.QuotaGB {
				b.Flags = append(b.Flags, fmt.Sprintf("This single request is %.0f%% of the team's whole quota.", 100*c.RequestGB/c.QuotaGB))
			}
		}
		if c.CapacityGB > 0 {
			b.Facts = append(b.Facts, fmt.Sprintf("Shared pool: %.0f GB capacity, %.0f GB used, %.0f GB reserved by other waiting or approved requests; %.1f%% full after this.", c.CapacityGB, c.UsedGB, c.ReservedGB, c.AfterPct))
			if !c.WithinLimit {
				b.Flags = append(b.Flags, fmt.Sprintf("The shared pool would pass its safety limit (%.1f%% full).", c.AfterPct))
			} else if c.AfterPct >= 70 {
				b.Flags = append(b.Flags, fmt.Sprintf("The shared pool would be %.1f%% full.", c.AfterPct))
			}
		}
	}
	if pl.Cost != nil {
		b.Facts = append(b.Facts, fmt.Sprintf("Estimated cost: $%.2f a month (showback, not billing).", pl.Cost.Total))
	}
	for _, n := range pl.Notes {
		b.Facts = append(b.Facts, n)
	}
	return b, nil
}

func poolName(resource string) string {
	switch resource {
	case "kafka_gb":
		return "Kafka"
	case "es_gb":
		return "Elasticsearch"
	case "redis_gb":
		return "Redis"
	}
	return strings.ReplaceAll(resource, "_", " ")
}

func kindName(t policy.ResourceType) string {
	switch t {
	case policy.Kafka:
		return "Kafka topic"
	case policy.ES:
		return "Elasticsearch index"
	case policy.Redis:
		return "Redis namespace"
	case policy.Kubernetes:
		return "Kubernetes namespace"
	}
	return string(t)
}
