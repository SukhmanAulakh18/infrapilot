package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/SukhmanAulakh18/infrapilot/internal/auth"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

const secret = "0123456789abcdef0123456789abcdef"

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func mint(args ...string) (string, string, int) {
	var o, e bytes.Buffer
	code := run(args, envOf(map[string]string{"INFRAPILOT_SECRET": secret}), &o, &e)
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
	if code := run([]string{"-sub", "x"}, envOf(map[string]string{"INFRAPILOT_SECRET": "short"}), &o, &e); code == 0 || !strings.Contains(e.String(), "INFRAPILOT_SECRET") {
		t.Errorf("a weak secret must be refused: %d %q", code, e.String())
	}
}

func TestKeygenThenMintWithPrivateKeyVerifiesWithPublicKeyOnly(t *testing.T) {
	var o, e bytes.Buffer
	if code := run([]string{"-keygen"}, envOf(nil), &o, &e); code != 0 {
		t.Fatalf("keygen exit %d: %s", code, e.String())
	}
	keys := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(o.String()), "\n") {
		k, v, _ := strings.Cut(l, "=")
		keys[k] = v
	}
	if keys["INFRAPILOT_PUBLIC_KEY"] == "" || keys["INFRAPILOT_PRIVATE_KEY"] == "" {
		t.Fatalf("keygen output: %q", o.String())
	}
	o.Reset()
	if code := run([]string{"-sub", "dana", "-roles", "tenant-developer", "-tenant", "acme"},
		envOf(map[string]string{"INFRAPILOT_PRIVATE_KEY": keys["INFRAPILOT_PRIVATE_KEY"]}), &o, &e); code != 0 {
		t.Fatalf("mint exit %d: %s", code, e.String())
	}
	server, err := auth.FromEnv(envOf(map[string]string{"INFRAPILOT_PUBLIC_KEY": keys["INFRAPILOT_PUBLIC_KEY"]}), "infrapilot", "infrapilot-api")
	if err != nil {
		t.Fatal(err)
	}
	if p, err := server.Verify(o.String()); err != nil || p.Subject != "dana" {
		t.Fatalf("%+v %v", p, err)
	}
	// a server holding only the public key cannot be the issuer
	if code := run([]string{"-sub", "x"}, envOf(map[string]string{"INFRAPILOT_PRIVATE_KEY": keys["INFRAPILOT_PRIVATE_KEY"], "INFRAPILOT_SECRET": secret}), &o, &e); code == 0 {
		t.Error("ambiguous key configuration accepted")
	}
}
