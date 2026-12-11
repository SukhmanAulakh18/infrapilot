// Package rbac implements InfraPilot's role model, permission matrix and
// the authorization rules from the spec (section 6): tenant isolation,
// separation of duties, agents never approve/apply, deny by default.
package rbac

import (
	"errors"
	"fmt"
)

type Kind string

const (
	KindHuman   Kind = "human"
	KindAgent   Kind = "agent"
	KindService Kind = "service"
)

type Role string

const (
	TenantViewer     Role = "tenant-viewer"
	TenantDeveloper  Role = "tenant-developer"
	TenantAdmin      Role = "tenant-admin"
	PlatformOperator Role = "platform-operator"
	PlatformApprover Role = "platform-approver"
	Auditor          Role = "auditor"
	Admin            Role = "admin"
)

type Permission string

const (
	ReadResources  Permission = "resources:read"
	CreateRequest  Permission = "requests:create"
	ApproveNonProd Permission = "requests:approve:nonprod"
	ApproveProd    Permission = "requests:approve:prod"
	ViewCapacity   Permission = "capacity:view"
	Rebalance      Permission = "capacity:rebalance"
	ReadAudit      Permission = "audit:read"
	ManageRoles    Permission = "iam:manage"
	Apply          Permission = "requests:apply"
	RevokeTokens   Permission = "tokens:revoke"
)

// AllPermissions lists every permission (used by matrix tests).
var AllPermissions = []Permission{
	ReadResources, CreateRequest, ApproveNonProd, ApproveProd,
	ViewCapacity, Rebalance, ReadAudit, ManageRoles, Apply, RevokeTokens,
}

// AllRoles lists every role (used by matrix tests).
var AllRoles = []Role{
	TenantViewer, TenantDeveloper, TenantAdmin, PlatformOperator,
	PlatformApprover, Auditor, Admin,
}

type scope int

const (
	scopeOwnTenant scope = iota + 1
	scopeAllTenants
)

type grant struct{ scope scope }

var roleGrants = map[Role]map[Permission]grant{
	TenantViewer: {ReadResources: {scopeOwnTenant}},
	TenantDeveloper: {
		ReadResources: {scopeOwnTenant}, CreateRequest: {scopeOwnTenant},
	},
	TenantAdmin: {
		ReadResources: {scopeOwnTenant}, CreateRequest: {scopeOwnTenant},
		ApproveNonProd: {scopeOwnTenant},
	},
	PlatformOperator: {
		ReadResources: {scopeAllTenants}, CreateRequest: {scopeAllTenants},
		ViewCapacity: {scopeAllTenants}, Rebalance: {scopeAllTenants},
	},
	PlatformApprover: {
		ReadResources: {scopeAllTenants}, ApproveNonProd: {scopeAllTenants},
		ApproveProd: {scopeAllTenants},
	},
	Auditor: {ReadAudit: {scopeAllTenants}},
	Admin:   {ManageRoles: {scopeAllTenants}, RevokeTokens: {scopeAllTenants}}, // admin can NOT approve
}

// agentAllowed is the only set of permissions an agent principal may ever
// hold, regardless of what roles a token claims (spec 6.3 rule 3).
var agentAllowed = map[Permission]bool{
	ReadResources: true, CreateRequest: true, ViewCapacity: true,
}

type Env string

// AllEnvs is a convenience for principals (and tests) that may use every environment.
var AllEnvs = []Env{EnvDev, EnvProd}

const (
	EnvDev  Env = "dev"
	EnvProd Env = "prod"
)

// Principal is an authenticated caller.
type Principal struct {
	Subject  string
	Kind     Kind
	Roles    []Role
	TenantID string
	Envs     []Env
}

var (
	ErrDenied   = errors.New("permission denied")
	ErrNotFound = errors.New("not found") // cross-tenant access looks like this
)

// Authorize decides whether p may exercise perm on a resource owned by
// targetTenant in env. Cross-tenant access returns ErrNotFound so tenants
// cannot probe for the existence of other tenants' resources.
func Authorize(p Principal, perm Permission, targetTenant string, env Env) error {
	if p.Subject == "" {
		return fmt.Errorf("%w: empty subject", ErrDenied)
	}
	if p.Kind == KindAgent && !agentAllowed[perm] {
		return fmt.Errorf("%w: agents may not use %s", ErrDenied, perm)
	}
	// Deny by default: an empty Envs list grants no environment at all.
	if env != "" && !hasEnv(p.Envs, env) {
		return fmt.Errorf("%w: environment %s not allowed", ErrDenied, env)
	}
	// Any role that grants the permission for this target wins, regardless
	// of role order. A grant that exists only for another tenant's scope
	// looks like "not found" so tenants cannot probe each other.
	wrongTenant := false
	for _, r := range p.Roles {
		g, ok := roleGrants[r][perm]
		if !ok {
			continue
		}
		if g.scope == scopeOwnTenant && p.TenantID != targetTenant {
			wrongTenant = true
			continue
		}
		return nil
	}
	if wrongTenant {
		return ErrNotFound
	}
	return fmt.Errorf("%w: no role grants %s", ErrDenied, perm)
}

// CanApprove enforces separation of duties on top of Authorize: nobody
// approves their own request, only humans approve (not agents, not service
// tokens), and prod needs a platform-approver.
func CanApprove(p Principal, requester string, tenant string, env Env) error {
	if p.Kind != KindHuman {
		return fmt.Errorf("%w: only humans may approve (token kind %q)", ErrDenied, p.Kind)
	}
	if p.Subject == requester {
		return fmt.Errorf("%w: self-approval is not allowed", ErrDenied)
	}
	perm := ApproveNonProd
	if env == EnvProd {
		perm = ApproveProd
	}
	return Authorize(p, perm, tenant, env)
}

// ProdQuorum reports whether the approver set satisfies the two-person
// rule: at least two distinct approvers, none of them the requester.
func ProdQuorum(requester string, approvers []string) bool {
	seen := map[string]bool{}
	for _, a := range approvers {
		if a != "" && a != requester {
			seen[a] = true
		}
	}
	return len(seen) >= 2
}

func hasEnv(envs []Env, e Env) bool {
	for _, x := range envs {
		if x == e {
			return true
		}
	}
	return false
}
