package service

import (
	"testing"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
)

func states(ss []Stage) string {
	out := ""
	for _, s := range ss {
		out += string(s.ID[0]) + ":" + string(s.State) + " "
	}
	return out
}

func get1(ss []Stage, id string) Stage {
	for _, s := range ss {
		if s.ID == id {
			return s
		}
	}
	return Stage{}
}

func TestRequestFlowTellsOnlyWhatTheRecordProves(t *testing.T) {
	base := Request{Requester: "dana", Needed: 2}
	cases := []struct {
		name     string
		status   Status
		approver int
		want     map[string]StageState
	}{
		{"pending", PendingApproval, 1, map[string]StageState{"submitted": StageDone, "checks": StageDone, "approvals": StageCurrent, "approved": StageTodo, "reconciler": StageTodo}},
		{"expired", Expired, 1, map[string]StageState{"approvals": StageBlocked, "approved": StageSkipped, "reconciler": StageSkipped}},
		{"approved", Approved, 2, map[string]StageState{"approvals": StageDone, "approved": StageDone, "reconciler": StageCurrent}},
		{"repaired", Repaired, 2, map[string]StageState{"reconciler": StageDone}},
		{"repair failed", RepairFailed, 2, map[string]StageState{"reconciler": StageBlocked}},
		{"unknown status", Status("weird"), 0, map[string]StageState{"approvals": StageTodo, "reconciler": StageTodo}},
	}
	for _, c := range cases {
		r := base
		r.Status = c.status
		r.Approvers = make([]string, c.approver)
		fl := RequestFlow(r)
		if len(fl) != len(stageIDs) {
			t.Fatalf("%s: %d stages", c.name, len(fl))
		}
		for id, want := range c.want {
			if got := get1(fl, id).State; got != want {
				t.Errorf("%s: %s is %s, want %s (%s)", c.name, id, got, want, states(fl))
			}
		}
	}
	// An approved request must never claim the reconciler finished: the record cannot prove it.
	r := base
	r.Status, r.Approvers = Approved, []string{"a", "b"}
	if get1(RequestFlow(r), "reconciler").State == StageDone {
		t.Fatal("approved must not claim the change was applied")
	}
	// Nothing may be done after a blocked stage.
	r.Status = Expired
	seenBlock := false
	for _, s := range RequestFlow(r) {
		if seenBlock && s.State == StageDone {
			t.Fatalf("a stage after the blocked one is done: %s", states(RequestFlow(r)))
		}
		seenBlock = seenBlock || s.State == StageBlocked
	}
}

func TestPlanFlowFollowsTheOrderChecksRun(t *testing.T) {
	viol := func(codes ...string) policy.Decision {
		d := policy.Decision{}
		for _, c := range codes {
			d.Violations = append(d.Violations, policy.Violation{Code: c})
		}
		return d
	}
	tracked := &CapacityReport{CapacityGB: 1000, AfterPct: 40, QuotaGB: 1000, RequestGB: 100, TenantUsedGB: 50}
	cases := []struct {
		name string
		plan Plan
		want string
	}{
		{"all clear", Plan{Decision: policy.Decision{Allowed: true}, RequiredApprovals: 2, Capacity: tracked},
			"p:done q:done c:done a:current "},
		{"policy fails: later checks not reached", Plan{Decision: viol("kafka_naming"), RequiredApprovals: 1},
			"p:blocked q:todo c:todo a:todo "},
		{"quota exceeded", Plan{Decision: viol("quota_exceeded"), Capacity: tracked},
			"p:done q:blocked c:done a:todo "},
		{"capacity exceeded", Plan{Decision: viol("capacity_exceeded"), Capacity: tracked},
			"p:done q:done c:blocked a:todo "},
		{"nothing tracked", Plan{Decision: policy.Decision{Allowed: true}, RequiredApprovals: 1, Capacity: &CapacityReport{}},
			"p:done q:skipped c:skipped a:current "},
		{"no capacity report at all", Plan{Decision: policy.Decision{Allowed: true}, RequiredApprovals: 1},
			"p:done q:skipped c:skipped a:current "},
	}
	for _, c := range cases {
		if got := states(PlanFlow(c.plan)); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

// Through the real service, not just hand-built plans.
func TestPlanFlowOnARealPlan(t *testing.T) {
	s := New(map[string]string{"acme": "B"}, 3600e9).WithCluster(ClusterState{KafkaGB: 1000})
	pl, err := s.PlanRequest(bg, devOf("acme"), kafkaSpec("acme", 0.1))
	if err != nil {
		t.Fatal(err)
	}
	if got := states(PlanFlow(pl)); got != "p:done q:done c:done a:current " {
		t.Fatalf("real plan flow: %s", got)
	}
}
