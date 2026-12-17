package service

import (
	"fmt"
	"math"
)

// StageState is where one step of a request's journey stands.
type StageState string

const (
	StageDone    StageState = "done"
	StageCurrent StageState = "current" // the step waiting on someone or something now
	StageBlocked StageState = "blocked" // stopped here
	StageTodo    StageState = "todo"    // not reached yet
	StageSkipped StageState = "skipped" // will not happen, or is not applicable
)

// Stage is one step of the journey, derived from real data and never invented.
// The UI only draws these, so the story it tells is the one tested here.
type Stage struct {
	ID     string     `json:"id"`
	Label  string     `json:"label"`
	State  StageState `json:"state"`
	Detail string     `json:"detail,omitempty"`
}

var (
	stageIDs = [...]string{"submitted", "checks", "approvals", "approved", "reconciler"}
)

// RequestFlow describes where an existing request is. It states only what the
// request record proves: an approved request is handed to the reconciler, but
// this record does not say whether it has been applied yet, so it never claims so.
func RequestFlow(r Request) []Stage {
	have, need := len(r.Approvers), r.Needed
	st := func(id, label string, s StageState, d string) Stage {
		return Stage{ID: id, Label: label, State: s, Detail: d}
	}
	out := []Stage{
		st("submitted", "Submitted", StageDone, "by "+r.Requester),
		st("checks", "Policy, quota, capacity", StageDone, "passed when submitted"),
	}
	quorum := fmt.Sprintf("%d of %d human approvals", have, need)
	switch r.Status {
	case PendingApproval:
		out = append(out,
			st("approvals", "Approvals", StageCurrent, quorum),
			st("approved", "Approved", StageTodo, ""),
			st("reconciler", "Reconciler", StageTodo, ""))
	case Expired:
		out = append(out,
			st("approvals", "Approvals", StageBlocked, "window closed with "+quorum),
			st("approved", "Approved", StageSkipped, ""),
			st("reconciler", "Reconciler", StageSkipped, ""))
	case ApplyFailed:
		out = append(out,
			st("approvals", "Approvals", StageDone, quorum),
			st("approved", "Approved", StageDone, ""),
			st("reconciler", "Reconciler", StageBlocked, "gave up: the reason is in the history; submit a corrected request"))
	case Declined:
		out = append(out,
			st("approvals", "Approvals", StageBlocked, "declined or withdrawn with "+quorum),
			st("approved", "Approved", StageSkipped, ""),
			st("reconciler", "Reconciler", StageSkipped, ""))
	case Approved:
		out = append(out,
			st("approvals", "Approvals", StageDone, quorum),
			st("approved", "Approved", StageDone, ""),
			st("reconciler", "Reconciler", StageCurrent, "handed over; apply progress is not shown here"))
	case Repaired:
		out = append(out,
			st("approvals", "Approvals", StageDone, quorum),
			st("approved", "Approved", StageDone, ""),
			st("reconciler", "Reconciler", StageDone, "repaired to the approved settings"))
	case RepairFailed:
		out = append(out,
			st("approvals", "Approvals", StageDone, quorum),
			st("approved", "Approved", StageDone, ""),
			st("reconciler", "Reconciler", StageBlocked, "repair failed; the reason is in the audit log"))
	case Adopted:
		out = append(out,
			st("approvals", "Approvals", StageDone, quorum),
			st("approved", "Approved", StageDone, ""),
			st("reconciler", "Reconciler", StageDone, "adopted: InfraPilot now manages the existing resource, which was not changed"))
	case AdoptFailed:
		out = append(out,
			st("approvals", "Approvals", StageDone, quorum),
			st("approved", "Approved", StageDone, ""),
			st("reconciler", "Reconciler", StageBlocked, "adoption failed; the reason is in the audit log"))
	case Retired:
		detail := "deleted from the platform; its quota is free"
		if r.RetireOf == "" {
			detail = "retired: deleted from the platform, quota freed"
		}
		out = append(out,
			st("approvals", "Approvals", StageDone, quorum),
			st("approved", "Approved", StageDone, ""),
			st("reconciler", "Reconciler", StageDone, detail))
	case RetireFailed:
		out = append(out,
			st("approvals", "Approvals", StageDone, quorum),
			st("approved", "Approved", StageDone, ""),
			st("reconciler", "Reconciler", StageBlocked, "could not delete it; the resource is still approved and in place. Read the history, then ask again"))
	default:
		out = append(out,
			st("approvals", "Approvals", StageTodo, quorum),
			st("approved", "Approved", StageTodo, ""),
			st("reconciler", "Reconciler", StageTodo, ""))
	}
	return out
}

// PlanFlow describes how a plan fared at each check, in the order the service
// runs them. A check that was never reached (because an earlier one failed) is
// todo, and a check that does not apply (capacity not tracked) is skipped.
func PlanFlow(p Plan) []Stage {
	var policyFail, quotaFail, capFail bool
	for _, v := range p.Decision.Violations {
		switch v.Code {
		case "quota_exceeded":
			quotaFail = true
		case "capacity_exceeded":
			capFail = true
		default:
			policyFail = true
		}
	}
	policy := Stage{ID: "policy", Label: "Policy", State: StageDone, Detail: "naming, limits, durability"}
	quota := Stage{ID: "quota", Label: "Quota", State: StageTodo}
	capacity := Stage{ID: "capacity", Label: "Capacity", State: StageTodo}
	approvals := Stage{ID: "approvals", Label: "Approvals", State: StageTodo, Detail: fmt.Sprintf("needs %d human(s)", p.RequiredApprovals)}
	if policyFail {
		policy.State, policy.Detail = StageBlocked, "a rule was violated"
		return []Stage{policy, quota, capacity, approvals}
	}
	c := p.Capacity
	switch {
	case quotaFail:
		quota.State = StageBlocked
	case c != nil && c.QuotaGB > 0:
		quota.State, quota.Detail = StageDone, fmt.Sprintf("%.0f of %.0f GB", math.Round(c.TenantUsedGB+c.RequestGB), c.QuotaGB)
	default:
		quota.State, quota.Detail = StageSkipped, "no limit for this tier"
	}
	switch {
	case capFail:
		capacity.State = StageBlocked
	case c != nil && c.CapacityGB > 0:
		capacity.State, capacity.Detail = StageDone, fmt.Sprintf("%.1f%% after this", c.AfterPct)
	default:
		capacity.State, capacity.Detail = StageSkipped, "not tracked for this backend"
	}
	if quotaFail && !capFail && c != nil && c.CapacityGB > 0 {
		capacity.State, capacity.Detail = StageDone, fmt.Sprintf("%.1f%% after this", c.AfterPct)
	}
	if !p.Decision.Allowed {
		return []Stage{policy, quota, capacity, approvals}
	}
	approvals.State = StageCurrent
	return []Stage{policy, quota, capacity, approvals}
}
