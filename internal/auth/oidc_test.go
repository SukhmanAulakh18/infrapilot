package auth

import (
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

const idp = "https://login.example.com/"

var idpKey = func() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
}()

func jwksFor(kid string, pub *rsa.PublicKey) []byte {
	e := big.NewInt(int64(pub.E)).Bytes()
	b, _ := json.Marshal(map[string]any{"keys": []map[string]string{{"kty": "RSA", "kid": kid, "use": "sig", "alg": "RS256",
		"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()), "e": base64.RawURLEncoding.EncodeToString(e)}}})
	return b
}

func testCfg() OIDCConfig {
	return OIDCConfig{Issuer: idp, Audience: "infrapilot", TenantClaim: "team", KindClaim: "kind",
		RoleMap: map[string]rbac.Role{"platform-approvers": rbac.PlatformApprover, "acme-devs": rbac.TenantDeveloper}}
}

func oidcVerifier(t *testing.T) *Verifier {
	ks, err := ParseRSAJWKS(jwksFor("k1", &idpKey.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	v, err := NewOIDCVerifier(ks, testCfg())
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// mint signs claims the way an identity provider would.
func mint(t *testing.T, key *rsa.PrivateKey, hdr map[string]any, claims map[string]any) string {
	t.Helper()
	h, _ := json.Marshal(hdr)
	c, _ := json.Marshal(claims)
	in := enc.EncodeToString(h) + "." + enc.EncodeToString(c)
	sum := sha256.Sum256([]byte(in))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return in + "." + enc.EncodeToString(sig)
}

func goodClaims() map[string]any {
	now := time.Now().Unix()
	return map[string]any{"iss": idp, "aud": "infrapilot", "sub": "00u123", "iat": now, "exp": now + 3600,
		"groups": []string{"acme-devs", "everyone"}, "team": "acme"}
}

var rs = map[string]any{"alg": "RS256", "kid": "k1", "typ": "JWT"}

func TestOIDCAcceptsAProviderTokenAndMapsClaims(t *testing.T) {
	v := oidcVerifier(t)
	claims := goodClaims() // one set of claims for both tokens: iat is in seconds and a tick between two calls changed the derived id
	p, meta, err := v.VerifyMeta(mint(t, idpKey, rs, claims))
	if err != nil {
		t.Fatal(err)
	}
	if p.Subject != "00u123" || p.Kind != rbac.KindHuman || p.TenantID != "acme" || len(p.Roles) != 1 || p.Roles[0] != rbac.TenantDeveloper {
		t.Fatalf("principal %+v: the unmapped group must grant nothing", p)
	}
	if len(p.Envs) != 2 || meta.Jti == "" {
		t.Fatalf("default envs and a derived jti expected: %+v %+v", p.Envs, meta)
	}
	_, meta2, _ := v.VerifyMeta(mint(t, idpKey, rs, claims))
	if meta2.Jti != meta.Jti {
		t.Fatal("a derived jti must be stable for the same token contents")
	}
}

func TestOIDCRejectsEveryWayOfForgingOrMisusingAToken(t *testing.T) {
	v := oidcVerifier(t)
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	with := func(f func(map[string]any)) string {
		c := goodClaims()
		f(c)
		return mint(t, idpKey, rs, c)
	}
	now := time.Now().Unix()
	// HS256 token whose secret is the provider's public modulus: the classic confusion attack.
	hs := func() string {
		h, _ := json.Marshal(map[string]any{"alg": "HS256", "kid": "k1"})
		c, _ := json.Marshal(goodClaims())
		in := enc.EncodeToString(h) + "." + enc.EncodeToString(c)
		m := hmac.New(sha256.New, idpKey.PublicKey.N.Bytes())
		m.Write([]byte(in))
		return in + "." + enc.EncodeToString(m.Sum(nil))
	}()
	none := enc.EncodeToString([]byte(`{"alg":"none","kid":"k1"}`)) + "." + enc.EncodeToString([]byte(`{"iss":"x"}`)) + "."
	good := mint(t, idpKey, rs, goodClaims())
	parts := strings.Split(good, ".")
	tampered := parts[0] + "." + enc.EncodeToString([]byte(strings.Replace(string(mustDecode(t, parts[1])), "acme-devs", "platform-approvers", 1))) + "." + parts[2]
	cases := map[string]string{
		"signed by another key":     mint(t, other, rs, goodClaims()),
		"unknown kid":               mint(t, idpKey, map[string]any{"alg": "RS256", "kid": "zzz"}, goodClaims()),
		"missing kid":               mint(t, idpKey, map[string]any{"alg": "RS256"}, goodClaims()),
		"hs256 with the public key": hs,
		"alg none":                  none,
		"tampered body":             tampered,
		"wrong issuer":              with(func(c map[string]any) { c["iss"] = "https://evil.example.com/" }),
		"wrong audience":            with(func(c map[string]any) { c["aud"] = "other-app" }),
		"expired":                   with(func(c map[string]any) { c["iat"], c["exp"] = now-7200, now-3600 }),
		"issued in the future":      with(func(c map[string]any) { c["iat"], c["exp"] = now+3600, now+7200 }),
		"lifetime over 24 hours":    with(func(c map[string]any) { c["exp"] = now + 90000 }),
		"exp before iat":            with(func(c map[string]any) { c["exp"] = now - 10 }),
		"no iat":                    with(func(c map[string]any) { delete(c, "iat") }),
		"no subject":                with(func(c map[string]any) { delete(c, "sub") }),
		"not yet valid":             with(func(c map[string]any) { c["nbf"] = now + 3600 }),
		"not a token":               "abc",
	}
	for name, tok := range cases {
		if _, _, err := v.VerifyMeta(tok); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestOIDCRejectsATeamIdTheServerWouldNeverAccept(t *testing.T) {
	v := oidcVerifier(t)
	for _, team := range []string{"Acme Corp", "acme-eu", "acme.eu", strings.Repeat("a", 33), "ACME"} {
		c := goodClaims()
		c["team"] = team
		if _, _, err := v.VerifyMeta(mint(t, idpKey, rs, c)); err == nil {
			t.Errorf("team %q accepted", team)
		}
	}
	c := goodClaims()
	delete(c, "team") // no team claim is fine: platform roles have none
	if p, _, err := v.VerifyMeta(mint(t, idpKey, rs, c)); err != nil || p.TenantID != "" {
		t.Fatalf("a token without a team must still verify: %+v %v", p, err)
	}
}

func TestOIDCAgentGroupsWinOverAnyKindClaim(t *testing.T) {
	ks, _ := ParseRSAJWKS(jwksFor("k1", &idpKey.PublicKey))
	cfg := testCfg()
	cfg.AgentGroups = map[string]bool{"ai-agents": true}
	cfg.RoleMap["ai-agents"] = rbac.TenantDeveloper
	v, err := NewOIDCVerifier(ks, cfg)
	if err != nil {
		t.Fatal(err)
	}
	c := goodClaims()
	c["groups"] = []string{"ai-agents", "platform-approvers"}
	c["kind"] = "human" // the provider says human; the group says agent, and the group wins
	p, _, err := v.VerifyMeta(mint(t, idpKey, rs, c))
	if err != nil || p.Kind != rbac.KindAgent {
		t.Fatalf("want an agent, got %+v %v", p, err)
	}
	if err := rbac.CanApprove(p, "dana", "", rbac.EnvDev); err == nil {
		t.Fatal("an agent must not approve even with the approver role")
	}
	c["groups"] = []string{"platform-approvers"}
	if p, _, _ := v.VerifyMeta(mint(t, idpKey, rs, c)); p.Kind != rbac.KindHuman {
		t.Fatalf("without an agent group the token stays human, got %s", p.Kind)
	}
}

func mustDecode(t *testing.T, s string) []byte {
	b, err := enc.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestOIDCClaimShapes(t *testing.T) {
	v := oidcVerifier(t)
	c := goodClaims()
	c["aud"] = []string{"something-else", "infrapilot"}
	c["groups"] = "platform-approvers" // one string, not a list
	c["kind"] = "agent"
	p, _, err := v.VerifyMeta(mint(t, idpKey, rs, c))
	if err != nil || p.Kind != rbac.KindAgent || len(p.Roles) != 1 || p.Roles[0] != rbac.PlatformApprover {
		t.Fatalf("%+v %v", p, err)
	}
	c["kind"] = "root" // unknown kind never raises privilege
	if p, _, _ := v.VerifyMeta(mint(t, idpKey, rs, c)); p.Kind != rbac.KindHuman {
		t.Fatalf("unknown kind must stay human, got %s", p.Kind)
	}
	c["groups"] = []string{"nobody-knows-this-group"}
	if p, _, err := v.VerifyMeta(mint(t, idpKey, rs, c)); err != nil || len(p.Roles) != 0 {
		t.Fatalf("an unmapped group grants no role: %+v %v", p, err)
	}
}

func TestOIDCVerifierCannotIssueAndIgnoresOurOwnTokens(t *testing.T) {
	v := oidcVerifier(t)
	if _, err := v.Issue(Claims{Sub: "x", Kind: rbac.KindHuman}, time.Hour); err == nil {
		t.Fatal("an OIDC verifier must not issue tokens")
	}
	dev, _ := NewVerifier([]byte(strings.Repeat("s", 32)), "infrapilot", "infrapilot-api")
	tok, _ := dev.Issue(Claims{Sub: "dana", Kind: rbac.KindHuman}, time.Hour)
	if _, _, err := v.VerifyMeta(tok); err == nil {
		t.Fatal("a development HS256 token must not verify in OIDC mode")
	}
}

func TestParseRSAJWKSRefusesWeakOrAmbiguousKeys(t *testing.T) {
	weak, _ := rsa.GenerateKey(rand.Reader, 1024)
	if _, err := ParseRSAJWKS(jwksFor("w", &weak.PublicKey)); err == nil {
		t.Error("a 1024-bit key must be refused")
	}
	odd := idpKey.PublicKey
	odd.E = 3
	if _, err := ParseRSAJWKS(jwksFor("e3", &odd)); err == nil {
		t.Error("exponent 3 must be refused")
	}
	if _, err := ParseRSAJWKS([]byte(`{"keys":[{"kty":"EC","kid":"a"}]}`)); err == nil {
		t.Error("a set with no RSA keys must be an error")
	}
	if _, err := ParseRSAJWKS([]byte(`{"keys":[{"kty":"RSA","n":"AQAB","e":"AQAB"}]}`)); err == nil {
		t.Error("a key without kid must be refused")
	}
}

func TestParseRoleMap(t *testing.T) {
	m, err := ParseRoleMap("platform=platform-operator, CN=acme devs=tenant-developer")
	if err != nil || m["platform"] != rbac.PlatformOperator || m["CN=acme devs"] != rbac.TenantDeveloper {
		t.Fatalf("%v %v", m, err)
	}
	for _, bad := range []string{"", "x", "g=superuser", "=admin"} {
		if _, err := ParseRoleMap(bad); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
}

func TestFromEnvOIDCNeedsItsSettingsAndExcludesTheOthers(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "jwks.json")
	if err := os.WriteFile(f, jwksFor("k1", &idpKey.PublicKey), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"INFRAPILOT_OIDC_JWKS": f, "INFRAPILOT_OIDC_ISSUER": idp, "INFRAPILOT_OIDC_AUDIENCE": "infrapilot",
		"INFRAPILOT_OIDC_ROLE_MAP": "acme-devs=tenant-developer"}
	get := func(k string) string { return env[k] }
	v, err := FromEnv(get, "infrapilot", "infrapilot-api")
	if err != nil {
		t.Fatal(err)
	}
	if p, _, err := v.VerifyMeta(mint(t, idpKey, rs, goodClaims())); err != nil || len(p.Roles) != 1 {
		t.Fatalf("a token from the configured provider must verify: %+v %v", p, err)
	}
	env["INFRAPILOT_SECRET"] = strings.Repeat("s", 32)
	if _, err := FromEnv(get, "infrapilot", "infrapilot-api"); err == nil {
		t.Fatal("OIDC together with another mode must be refused")
	}
	delete(env, "INFRAPILOT_SECRET")
	delete(env, "INFRAPILOT_OIDC_ROLE_MAP")
	if _, err := FromEnv(get, "infrapilot", "infrapilot-api"); err == nil {
		t.Fatal("OIDC without a role map must be refused: nobody would have permissions")
	}
}

func TestFromEnvReadsAgentGroups(t *testing.T) {
	f := filepath.Join(t.TempDir(), "jwks.json")
	_ = os.WriteFile(f, jwksFor("k1", &idpKey.PublicKey), 0o600)
	env := map[string]string{"INFRAPILOT_OIDC_JWKS": f, "INFRAPILOT_OIDC_ISSUER": idp, "INFRAPILOT_OIDC_AUDIENCE": "infrapilot",
		"INFRAPILOT_OIDC_ROLE_MAP": "bots=tenant-developer", "INFRAPILOT_OIDC_AGENT_GROUPS": " bots , other ", "INFRAPILOT_OIDC_TENANT_CLAIM": "team"}
	v, err := FromEnv(func(k string) string { return env[k] }, "infrapilot", "infrapilot-api")
	if err != nil {
		t.Fatal(err)
	}
	c := goodClaims()
	c["iss"], c["groups"] = idp, []string{"bots"}
	if p, _, err := v.VerifyMeta(mint(t, idpKey, rs, c)); err != nil || p.Kind != rbac.KindAgent {
		t.Fatalf("a token in an agent group must be an agent: %+v %v", p, err)
	}
}

func TestOIDCReloadRotatesKeys(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "jwks.json")
	_ = os.WriteFile(f, jwksFor("k1", &idpKey.PublicKey), 0o600)
	ks, _ := LoadRSAForTest(t, f)
	v, _ := NewOIDCVerifier(ks, testCfg())
	if _, _, err := v.VerifyMeta(mint(t, idpKey, rs, goodClaims())); err != nil {
		t.Fatal(err)
	}
	next, _ := rsa.GenerateKey(rand.Reader, 2048)
	_ = os.WriteFile(f, jwksFor("k2", &next.PublicKey), 0o600)
	if err := v.Reload(t.Context(), f); err != nil {
		t.Fatal(err)
	}
	if _, _, err := v.VerifyMeta(mint(t, idpKey, rs, goodClaims())); err == nil {
		t.Fatal("a removed key must stop verifying after a reload")
	}
	if _, _, err := v.VerifyMeta(mint(t, next, map[string]any{"alg": "RS256", "kid": "k2"}, goodClaims())); err != nil {
		t.Fatalf("the new key must verify: %v", err)
	}
	_ = os.WriteFile(f, []byte(`{"keys":[]}`), 0o600)
	if err := v.Reload(t.Context(), f); err == nil {
		t.Fatal("an empty key set must not replace the good one")
	}
	if _, _, err := v.VerifyMeta(mint(t, next, map[string]any{"alg": "RS256", "kid": "k2"}, goodClaims())); err != nil {
		t.Fatal("keys must be unchanged after a refused reload")
	}
}

func LoadRSAForTest(t *testing.T, path string) (RSAKeySet, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return ParseRSAJWKS(b)
}
