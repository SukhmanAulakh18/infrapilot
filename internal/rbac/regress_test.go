package rbac

import "testing"

// A principal holding both a tenant-scoped role and a platform-scoped role
// must get the platform role's reach. Role order must not matter.
func TestRoleOrderDoesNotHideBroaderGrant(t *testing.T) {
	for _, roles := range [][]Role{{TenantDeveloper, PlatformOperator}, {PlatformOperator, TenantDeveloper}} {
		p := Principal{Subject: "u", Kind: KindHuman, Roles: roles, TenantID: "acme"}
		if err := Authorize(p, CreateRequest, "globex", EnvDev); err != nil {
			t.Errorf("roles %v: cross-tenant create via platform-operator denied: %v", roles, err)
		}
	}
}
