package rbac

import (
	"errors"
	"testing"
)

// expected: role -> permissions it holds on its own tenant.
var expected = map[Role][]Permission{
	TenantViewer:     {ReadResources},
	TenantDeveloper:  {ReadResources, CreateRequest},
	TenantAdmin:      {ReadResources, CreateRequest, ApproveNonProd},
	PlatformOperator: {ReadResources, CreateRequest, ViewCapacity, Rebalance},
	PlatformApprover: {ReadResources, ApproveNonProd, ApproveProd},
	Auditor:          {ReadAudit},
	Admin:            {ManageRoles, RevokeTokens},
}

func has(list []Permission, p Permission) bool {
	for _, x := range list {
		if x == p {
			return true
		}
	}
	return false
}

// Every role x every permission x own/other tenant.
func TestMatrix(t *testing.T) {
	for _, role := range AllRoles {
		for _, perm := range AllPermissions {
			p := Principal{Subject: "u", Kind: KindHuman, Envs: AllEnvs, Roles: []Role{role}, TenantID: "acme"}
			want := has(expected[role], perm)

			err := Authorize(p, perm, "acme", EnvDev)
			if want && err != nil {
				t.Errorf("%s/%s own tenant: want allow, got %v", role, perm, err)
			}
			if !want && !errors.Is(err, ErrDenied) {
				t.Errorf("%s/%s own tenant: want denied, got %v", role, perm, err)
			}

			err = Authorize(p, perm, "other", EnvDev)
			tenantScoped := role == TenantViewer || role == TenantDeveloper || role == TenantAdmin
			switch {
			case want && tenantScoped && !errors.Is(err, ErrNotFound):
				t.Errorf("%s/%s other tenant: want not-found, got %v", role, perm, err)
			case want && !tenantScoped && err != nil:
				t.Errorf("%s/%s other tenant: want allow (platform scope), got %v", role, perm, err)
			case !want && !errors.Is(err, ErrDenied):
				t.Errorf("%s/%s other tenant: want denied, got %v", role, perm, err)
			}
		}
	}
}

func TestAdminCannotApprove(t *testing.T) {
	p := Principal{Subject: "root", Kind: KindHuman, Envs: AllEnvs, Roles: []Role{Admin}}
	for _, env := range []Env{EnvDev, EnvProd} {
		if err := CanApprove(p, "someone", "acme", env); err == nil {
			t.Fatalf("admin approved in %s", env)
		}
	}
}

func TestTenantAdminCannotApproveProd(t *testing.T) {
	p := Principal{Subject: "ta", Kind: KindHuman, Envs: AllEnvs, Roles: []Role{TenantAdmin}, TenantID: "acme"}
	if err := CanApprove(p, "dev1", "acme", EnvProd); err == nil {
		t.Fatal("tenant admin approved prod")
	}
	if err := CanApprove(p, "dev1", "acme", EnvDev); err != nil {
		t.Fatalf("tenant admin should approve non-prod: %v", err)
	}
}

func TestSelfApprovalDenied(t *testing.T) {
	p := Principal{Subject: "pa", Kind: KindHuman, Envs: AllEnvs, Roles: []Role{PlatformApprover}}
	if err := CanApprove(p, "pa", "acme", EnvProd); err == nil {
		t.Fatal("self-approval allowed")
	}
}

// A signed token may claim any roles; agents still can't approve/apply.
func TestAgentNeverApprovesOrApplies(t *testing.T) {
	roles := [][]Role{{PlatformApprover}, {Admin}, {TenantAdmin}, {PlatformApprover, Admin, TenantAdmin}}
	for _, rs := range roles {
		p := Principal{Subject: "bot", Kind: KindAgent, Envs: AllEnvs, Roles: rs, TenantID: "acme"}
		for _, perm := range []Permission{ApproveNonProd, ApproveProd, Apply, ManageRoles, Rebalance, ReadAudit} {
			if err := Authorize(p, perm, "acme", EnvDev); err == nil {
				t.Errorf("agent with %v got %s", rs, perm)
			}
		}
	}
	dev := Principal{Subject: "bot", Kind: KindAgent, Envs: AllEnvs, Roles: []Role{TenantDeveloper}, TenantID: "acme"}
	if err := Authorize(dev, CreateRequest, "acme", EnvDev); err != nil {
		t.Fatalf("agent developer should propose: %v", err)
	}
}

func TestEnvRestriction(t *testing.T) {
	p := Principal{Subject: "d", Kind: KindHuman, Roles: []Role{TenantDeveloper}, TenantID: "acme", Envs: []Env{EnvDev}}
	if err := Authorize(p, CreateRequest, "acme", EnvProd); err == nil {
		t.Fatal("dev-only principal reached prod")
	}
}

func TestDenyByDefault(t *testing.T) {
	if err := Authorize(Principal{Subject: "x", Kind: KindHuman}, ReadResources, "acme", EnvDev); err == nil {
		t.Fatal("principal with no roles was allowed")
	}
	if err := Authorize(Principal{Kind: KindHuman, Envs: AllEnvs, Roles: []Role{Admin}}, ManageRoles, "", EnvDev); err == nil {
		t.Fatal("empty subject was allowed")
	}
	if err := Authorize(Principal{Subject: "x", Kind: KindHuman, Envs: AllEnvs, Roles: []Role{"made-up"}}, ReadResources, "", EnvDev); err == nil {
		t.Fatal("unknown role was allowed")
	}
}

func TestProdQuorum(t *testing.T) {
	cases := []struct {
		name string
		req  string
		apps []string
		want bool
	}{
		{"two distinct", "r", []string{"a", "b"}, true},
		{"same approver twice", "r", []string{"a", "a"}, false},
		{"requester counts for nothing", "r", []string{"r", "a"}, false},
		{"one", "r", []string{"a"}, false},
		{"none", "r", nil, false},
	}
	for _, c := range cases {
		if got := ProdQuorum(c.req, c.apps); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}
