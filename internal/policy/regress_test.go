package policy

import "testing"

// Access patterns must be a single tenant-prefixed pattern; comma lists,
// brackets or embedded wildcards must not smuggle in other tenants' indices.
func TestESAccessPatternSmuggling(t *testing.T) {
	for _, bad := range []string{"acme-*,other-*", "acme-*, *", "acme-a,globex-b", "acme-*/../x", "acme-*\nother-*", "acme- *", "acme-*,"} {
		r := goodIndex()
		r.AccessRoles = []string{bad}
		if Evaluate(r).Allowed {
			t.Errorf("pattern %q was allowed", bad)
		}
	}
	for _, ok := range []string{"acme-*", "acme-audit", "acme-audit-2026"} {
		r := goodIndex()
		r.AccessRoles = []string{ok}
		if !Evaluate(r).Allowed {
			t.Errorf("pattern %q wrongly denied", ok)
		}
	}
}
