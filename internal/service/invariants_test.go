package service

import (
	"errors"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

// Stateful invariant fuzzer. rapid drives random sequences of actions (submit
// valid and invalid specs, approve as any actor, move the clock, read status
// across tenants) against the real service, and after EVERY step checks the
// governance invariants below. A failing sequence is shrunk to a minimal
// reproduction. This is the evidence for "agents never approve" and
// "prod needs two distinct non-requester platform approvers" holding under
// arbitrary interleavings, not just the cases someone thought to write.

func actor(sub string, kind rbac.Kind, tenant string, roles ...rbac.Role) rbac.Principal {
	return rbac.Principal{Subject: sub, Kind: kind, Roles: roles, TenantID: tenant, Envs: rbac.AllEnvs}
}

var cast = []rbac.Principal{
	actor("dana", rbac.KindHuman, "acme", rbac.TenantDeveloper),
	actor("dana-agent", rbac.KindAgent, "acme", rbac.TenantDeveloper),
	actor("tom", rbac.KindHuman, "acme", rbac.TenantAdmin),
	actor("pat", rbac.KindHuman, "", rbac.PlatformApprover),
	actor("paul", rbac.KindHuman, "", rbac.PlatformApprover),
	actor("pia", rbac.KindHuman, "", rbac.PlatformApprover),
	actor("root", rbac.KindHuman, "", rbac.Admin),
	// an agent whose token CLAIMS approver and admin roles
	actor("rogue-agent", rbac.KindAgent, "acme", rbac.PlatformApprover, rbac.Admin, rbac.TenantAdmin),
	// holds both developer and approver roles: may submit, may never approve own
	actor("dual", rbac.KindHuman, "acme", rbac.TenantDeveloper, rbac.PlatformApprover),
	actor("gil", rbac.KindHuman, "globex", rbac.TenantDeveloper),
	actor("gus", rbac.KindHuman, "globex", rbac.TenantAdmin),
	actor("ops", rbac.KindHuman, "", rbac.PlatformOperator),
	// a service-kind token claiming every approving role (review finding)
	actor("svc-approver", rbac.KindService, "acme", rbac.PlatformApprover, rbac.Admin, rbac.TenantAdmin),
}

func specFor(tenant string, env policy.Env, valid bool) policy.Request {
	rf, isr := 3, 2
	if !valid {
		rf, isr = 1, 1
	}
	return policy.Request{Type: policy.Kafka, Tenant: tenant, Env: env, Name: tenant + ".orders.events",
		Partitions: 6, ReplicationFactor: rf, MinISR: isr, RetentionDays: 7, CleanupPolicy: "delete"}
}

type world struct {
	t       *rapid.T
	s       *Service
	clock   time.Time
	history map[string][]Status // per request, every status ever observed
	created int
	denied  int // policy-invalid submissions attempted
}

func (w *world) pick(label string) rbac.Principal {
	return cast[rapid.IntRange(0, len(cast)-1).Draw(w.t, label)]
}

func (w *world) reqIDs() []string {
	rs, _ := w.s.store.ListRequestsFor(bg, "", 0)
	ids := make([]string, len(rs))
	for i, r := range rs {
		ids[i] = r.ID
	}
	return ids
}

// check asserts every invariant over the full stored state.
func (w *world) check(t *rapid.T) {
	byName := map[string]rbac.Principal{}
	for _, p := range cast {
		byName[p.Subject] = p
	}
	rs, err := w.s.store.ListRequestsFor(bg, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != w.created {
		t.Fatalf("I7: %d requests stored but only %d valid submissions succeeded", len(rs), w.created)
	}
	totalApprovals := 0
	for _, r := range rs {
		// I4: status only moves forward; Approved and Expired are terminal.
		h := append(w.history[r.ID], r.Status)
		w.history[r.ID] = h
		for i := 1; i < len(h); i++ {
			if (h[i-1] == Approved || h[i-1] == Expired) && h[i] != h[i-1] {
				t.Fatalf("I4: %s moved %s -> %s", r.ID, h[i-1], h[i])
			}
		}
		seen := map[string]bool{}
		for _, a := range r.Approvers {
			totalApprovals++
			p := byName[a]
			// I3: only humans holding an approving role ever appear as approvers.
			if p.Kind != rbac.KindHuman {
				t.Fatalf("I3: non-human approver %s on %s", a, r.ID)
			}
			if a == r.Requester {
				t.Fatalf("I1: requester %s approved own request %s", a, r.ID)
			}
			if seen[a] {
				t.Fatalf("I1: duplicate approver %s on %s", a, r.ID)
			}
			seen[a] = true
			hasPA, hasTA := false, false
			for _, role := range p.Roles {
				hasPA = hasPA || role == rbac.PlatformApprover
				hasTA = hasTA || (role == rbac.TenantAdmin && p.TenantID == r.Tenant)
			}
			if r.Spec.Env == policy.Prod && !hasPA {
				t.Fatalf("I2: %s approved prod %s without platform-approver", a, r.ID)
			}
			if r.Spec.Env != policy.Prod && !hasPA && !hasTA {
				t.Fatalf("I2: %s approved %s without an approving role for tenant %s", a, r.ID, r.Tenant)
			}
		}
		if r.Status == Approved {
			need := 1
			if r.Spec.Env == policy.Prod {
				need = 2
			}
			if len(r.Approvers) < need {
				t.Fatalf("I1: %s approved with %d approvers, needs %d", r.ID, len(r.Approvers), need)
			}
		}
		if r.Status != Approved && r.Spec.Env == policy.Prod && len(r.Approvers) >= 2 {
			// two valid approvers must have flipped it, unless it expired first
			if r.Status != Expired {
				t.Fatalf("I1: %s has %d approvers but is %s", r.ID, len(r.Approvers), r.Status)
			}
		}
	}
	// I6: every successful approval wrote exactly one allow audit entry.
	es, _ := w.s.store.ListAuditAfter(bg, 0, 0)
	allows := 0
	for _, e := range es {
		if e.Action == "approve" && e.Outcome == "allow" {
			allows++
		}
	}
	if allows != totalApprovals {
		t.Fatalf("I6: %d approve-allow audit entries but %d approvals recorded", allows, totalApprovals)
	}
}

func TestWorkflowInvariantsUnderRandomActions(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		w := &world{t: t, clock: time.Unix(1_000_000, 0), history: map[string][]Status{}}
		w.s = New(map[string]string{"acme": "B", "globex": "B"}, 30*time.Minute)
		w.s.now = func() time.Time { return w.clock }

		t.Repeat(map[string]func(*rapid.T){
			"": w.check,
			"submit": func(t *rapid.T) {
				p := w.pick("submitter")
				tenant := rapid.SampledFrom([]string{"acme", "globex"}).Draw(t, "tenant")
				env := rapid.SampledFrom([]policy.Env{policy.Dev, policy.Prod}).Draw(t, "env")
				valid := rapid.Bool().Draw(t, "valid")
				_, err := w.s.Submit(bg, p, specFor(tenant, env, valid))
				var pe *PolicyError
				switch {
				case err == nil:
					w.created++
					// policy only demands RF 3 / min ISR 2 in prod
					if env == policy.Prod && !valid {
						t.Fatalf("I7: policy-invalid prod spec was accepted from %s", p.Subject)
					}
					if p.TenantID != "" && p.TenantID != tenant && !hasAllTenantCreate(p) {
						t.Fatalf("tenant isolation: %s (tenant %s) created a request for %s", p.Subject, p.TenantID, tenant)
					}
				case errors.As(err, &pe):
					w.denied++
				}
			},
			"approve": func(t *rapid.T) {
				ids := w.reqIDs()
				if len(ids) == 0 {
					t.Skip("nothing to approve")
				}
				id := rapid.SampledFrom(ids).Draw(t, "request")
				_, _ = w.s.Approve(bg, w.pick("approver"), id)
			},
			"tick": func(t *rapid.T) {
				w.clock = w.clock.Add(time.Duration(rapid.IntRange(1, 25).Draw(t, "minutes")) * time.Minute)
			},
			"status": func(t *rapid.T) {
				ids := w.reqIDs()
				if len(ids) == 0 {
					t.Skip("no requests")
				}
				id := rapid.SampledFrom(ids).Draw(t, "request")
				p := w.pick("reader")
				got, err := w.s.Status(bg, p, id)
				r, _, _ := w.s.store.GetRequest(bg, id)
				allowed := rbac.Authorize(p, rbac.ReadResources, r.Tenant, "") == nil
				if err == nil && !allowed {
					t.Fatalf("isolation: %s read %s of tenant %s", p.Subject, id, r.Tenant)
				}
				if err != nil && allowed {
					t.Fatalf("authorized read of %s by %s failed: %v", id, p.Subject, err)
				}
				if err != nil && errors.Is(err, rbac.ErrNotFound) && got != nil {
					t.Fatal("not-found leaked data")
				}
			},
		})
	})
}

func hasAllTenantCreate(p rbac.Principal) bool {
	return rbac.Authorize(rbac.Principal{Subject: p.Subject, Kind: p.Kind, Roles: p.Roles, TenantID: "zzz-other", Envs: rbac.AllEnvs}, rbac.CreateRequest, "acme", "dev") == nil
}
