package auth

import (
	"strings"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/platformhub/internal/rbac"
)

var secret = []byte("0123456789abcdef0123456789abcdef")

func newV(t *testing.T) *Verifier {
	t.Helper()
	v, err := NewVerifier(secret, "platformhub", "platformhub-api")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func good(t *testing.T, v *Verifier) string {
	t.Helper()
	tok, err := v.Issue(Claims{Sub: "alice", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.TenantDeveloper}, Tenant: "acme"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestRoundTrip(t *testing.T) {
	v := newV(t)
	p, err := v.Verify(good(t, v))
	if err != nil || p.Subject != "alice" || p.TenantID != "acme" {
		t.Fatalf("got %+v %v", p, err)
	}
}

func TestShortSecretRejected(t *testing.T) {
	if _, err := NewVerifier([]byte("short"), "i", "a"); err == nil {
		t.Fatal("short secret accepted")
	}
}

func TestTampering(t *testing.T) {
	v := newV(t)
	tok := good(t, v)
	p := strings.Split(tok, ".")

	// swap payload for one claiming platform-approver
	forged := enc.EncodeToString([]byte(`{"sub":"alice","kind":"human","roles":["platform-approver"],"iss":"platformhub","aud":"platformhub-api","exp":9999999999}`))
	cases := map[string]string{
		"payload swapped": p[0] + "." + forged + "." + p[2],
		"bad signature":   p[0] + "." + p[1] + "." + enc.EncodeToString([]byte("nope")),
		"alg none":        enc.EncodeToString([]byte(`{"alg":"none"}`)) + "." + p[1] + ".",
		"alg HS512":       enc.EncodeToString([]byte(`{"alg":"HS512"}`)) + "." + p[1] + "." + p[2],
		"two parts":       p[0] + "." + p[1],
		"empty":           "",
		"garbage":         "a.b.c",
	}
	for name, tk := range cases {
		if _, err := v.Verify(tk); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestExpiredWrongAudIssuerKey(t *testing.T) {
	v := newV(t)
	old := &Verifier{secret: secret, iss: "platformhub", aud: "platformhub-api", now: func() time.Time { return time.Now().Add(-2 * time.Hour) }}
	tok, _ := old.Issue(Claims{Sub: "a", Kind: rbac.KindHuman}, time.Hour)
	if _, err := v.Verify(tok); err == nil {
		t.Error("expired token accepted")
	}

	other, _ := NewVerifier(secret, "platformhub", "someone-else")
	tok, _ = other.Issue(Claims{Sub: "a", Kind: rbac.KindHuman}, time.Hour)
	if _, err := v.Verify(tok); err == nil {
		t.Error("wrong audience accepted")
	}

	other, _ = NewVerifier(secret, "evil", "platformhub-api")
	tok, _ = other.Issue(Claims{Sub: "a", Kind: rbac.KindHuman}, time.Hour)
	if _, err := v.Verify(tok); err == nil {
		t.Error("wrong issuer accepted")
	}

	other, _ = NewVerifier([]byte("ffffffffffffffffffffffffffffffff"), "platformhub", "platformhub-api")
	tok, _ = other.Issue(Claims{Sub: "a", Kind: rbac.KindHuman}, time.Hour)
	if _, err := v.Verify(tok); err == nil {
		t.Error("wrong key accepted")
	}
}

func TestUnknownKindRejected(t *testing.T) {
	v := newV(t)
	tok, _ := v.Issue(Claims{Sub: "a", Kind: "wizard"}, time.Hour)
	if _, err := v.Verify(tok); err == nil {
		t.Error("unknown kind accepted")
	}
}

// End to end: a forged-role agent token verifies, but RBAC still refuses it.
func TestAgentTokenClaimingApproverStillDenied(t *testing.T) {
	v := newV(t)
	tok, _ := v.Issue(Claims{Sub: "bot", Kind: rbac.KindAgent, Roles: []rbac.Role{rbac.PlatformApprover}}, time.Hour)
	p, err := v.Verify(tok)
	if err != nil {
		t.Fatal(err)
	}
	if err := rbac.CanApprove(p, "alice", "acme", rbac.EnvProd); err == nil {
		t.Fatal("agent approved prod")
	}
}
