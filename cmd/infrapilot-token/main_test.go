package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/SukhmanAulakh18/infrapilot/internal/auth"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

const secret = "0123456789abcdef0123456789abcdef"

func mint(args ...string) (string, string, int) {
	var o, e bytes.Buffer
	code := run(args, secret, &o, &e)
	return o.String(), e.String(), code
}

func TestMintedTokenVerifiesAndCarriesClaims(t *testing.T) {
	tok, _, code := mint("-sub", "dana", "-roles", "tenant-developer", "-tenant", "acme", "-envs", "dev")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	v, _ := auth.NewVerifier([]byte(secret), "infrapilot", "infrapilot-api")
	p, err := v.Verify(tok)
	if err != nil || p.Subject != "dana" || p.TenantID != "acme" || p.Kind != rbac.KindHuman ||
		len(p.Roles) != 1 || p.Roles[0] != rbac.TenantDeveloper || len(p.Envs) != 1 || p.Envs[0] != rbac.EnvDev {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestRefusesBadInput(t *testing.T) {
	for name, args := range map[string][]string{
		"no subject":   {"-roles", "admin"},
		"ttl too long": {"-sub", "x", "-ttl", "9000h"},
		"ttl zero":     {"-sub", "x", "-ttl", "0s"},
		"unknown kind": {"-sub", "x", "-kind", "wizard"},
	} {
		if out, _, code := mint(args...); code == 0 || out != "" {
			t.Errorf("%s: exit %d, printed %q", name, code, out)
		}
	}
	var o, e bytes.Buffer
	if code := run([]string{"-sub", "x"}, "short", &o, &e); code == 0 || !strings.Contains(e.String(), "INFRAPILOT_SECRET") {
		t.Errorf("a weak secret must be refused: %d %q", code, e.String())
	}
}
