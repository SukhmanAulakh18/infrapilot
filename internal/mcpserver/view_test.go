package mcpserver

import (
	"strings"
	"testing"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/service"
)

// An agent acts on next_action, so no status may leave it saying "none" unless nothing
// is left to do. A request that was declined or could not be applied once did.
func TestEveryStatusTellsTheAgentWhatHappensNext(t *testing.T) {
	for _, st := range []service.Status{service.PendingApproval, service.Approved, service.Expired,
		service.Declined, service.ApplyFailed, service.Repaired, service.RepairFailed} {
		v := view(service.Request{ID: "req-1", Tenant: "acme", Status: st, Needed: 1, Spec: policy.Request{Env: policy.Dev, Name: "acme:x"}})
		if v.NextAction == "" || v.NextAction == "none" {
			t.Errorf("status %s: next_action is %q", st, v.NextAction)
		}
	}
	v := view(service.Request{Status: service.ApplyFailed, Spec: policy.Request{Name: "acme:x"}})
	if want := "request_history"; !strings.Contains(v.NextAction, want) {
		t.Errorf("apply_failed should point at %s: %q", want, v.NextAction)
	}
}
