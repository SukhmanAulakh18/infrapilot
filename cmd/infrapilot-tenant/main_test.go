package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
)

type fake struct{ id, tier string }

func (f *fake) UpsertTenant(_ context.Context, id, tier string) error {
	if err := policy.ValidTenantID(id); err != nil { // the real store does the same
		return err
	}
	f.id, f.tier = id, tier
	return nil
}
func (f *fake) Close() {}

func runWith(f *fake, dsn string, args ...string) (int, string) {
	var out, errb bytes.Buffer
	env := func(k string) string {
		if k == "DATABASE_URL" {
			return dsn
		}
		return ""
	}
	code := run(args, env, &out, &errb, func(context.Context, string) (tenantStore, error) { return f, nil })
	return code, out.String() + errb.String()
}

func TestCreatesATenant(t *testing.T) {
	f := &fake{}
	if code, msg := runWith(f, "postgres://x", "-id", "acme", "-tier", "B"); code != 0 || f.id != "acme" || f.tier != "B" {
		t.Fatalf("code %d %q %+v", code, msg, f)
	}
}

func TestRefusesBadInput(t *testing.T) {
	for name, tc := range map[string]struct {
		dsn  string
		args []string
	}{
		"prefix-able id": {"postgres://x", []string{"-id", "acme-eu", "-tier", "B"}},
		"unknown tier":   {"postgres://x", []string{"-id", "acme", "-tier", "Z"}},
		"no database":    {"", []string{"-id", "acme", "-tier", "B"}},
	} {
		f := &fake{}
		if code, msg := runWith(f, tc.dsn, tc.args...); code == 0 || f.id != "" || !strings.Contains(msg, "infrapilot-tenant") && !strings.Contains(msg, "tenant id") {
			t.Errorf("%s: code %d %q %+v", name, code, msg, f)
		}
	}
}

func TestABadIdIsReportedBeforeTheDatabaseIsNeeded(t *testing.T) {
	code, msg := runWith(&fake{}, "", "-id", "Acme_EU", "-tier", "B") // no DATABASE_URL, and a bad id
	if code == 0 || !strings.Contains(msg, "tenant id") {
		t.Fatalf("want the id named as the problem, got %d %q", code, msg)
	}
}
