package rbac

import "testing"

// A principal holding both a tenant-scoped role and a platform-scoped role
// must get the platform role's reach. Role order must not matter.
func TestRoleOrderDoesNotHideBroaderGrant(t *testing.T) {
	for _, roles := range [][]Role{{TenantDeveloper, PlatformOperator}, {PlatformOperator, TenantDeveloper}} {
		p := Principal{Subject: "u", Kind: KindHuman, Envs: AllEnvs, Roles: roles, TenantID: "acme"}
		if err := Authorize(p, CreateRequest, "globex", EnvDev); err != nil {
			t.Errorf("roles %v: cross-tenant create via platform-operator denied: %v", roles, err)
		}
	}
}

// Deny by default: a principal with no environments can use none, while
// the same principal with environments listed can.
func TestEmptyEnvsGrantsNothing(t *testing.T) {
	p := Principal{Subject: "u", Kind: KindHuman, Roles: []Role{TenantDeveloper}, TenantID: "acme"}
	for _, e := range []Env{EnvDev, EnvProd} {
		if err := Authorize(p, CreateRequest, "acme", e); err == nil {
			t.Errorf("no-Envs principal allowed in %s", e)
		}
	}
	p.Envs = []Env{EnvDev}
	if err := Authorize(p, CreateRequest, "acme", EnvDev); err != nil {
		t.Errorf("dev-listed principal denied in dev: %v", err)
	}
	if err := Authorize(p, CreateRequest, "acme", EnvProd); err == nil {
		t.Error("dev-listed principal allowed in prod")
	}
}

// Found by external review: CanApprove blocked only agent tokens, so a
// service-kind token holding an approver role could approve, and count toward
// the two-person prod quorum. Approval is for humans.
func TestOnlyHumansCanApprove(t *testing.T) {
	for _, kind := range []Kind{KindService, KindAgent} {
		p := Principal{Subject: "bot", Kind: kind, Roles: []Role{PlatformApprover, TenantAdmin, Admin}, TenantID: "acme", Envs: AllEnvs}
		for _, env := range []Env{EnvDev, EnvProd} {
			if err := CanApprove(p, "someone-else", "acme", env); err == nil {
				t.Errorf("%s token approved in %s", kind, env)
			}
		}
	}
	human := Principal{Subject: "pat", Kind: KindHuman, Roles: []Role{PlatformApprover}, Envs: AllEnvs}
	if err := CanApprove(human, "dana", "acme", EnvProd); err != nil {
		t.Errorf("a human approver must still be able to approve: %v", err)
	}
}
