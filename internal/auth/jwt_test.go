package auth

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

var secret = []byte("0123456789abcdef0123456789abcdef")

func newV(t *testing.T) *Verifier {
	t.Helper()
	v, err := NewVerifier(secret, "infrapilot", "infrapilot-api")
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
	forged := enc.EncodeToString([]byte(`{"sub":"alice","kind":"human","roles":["platform-approver"],"iss":"infrapilot","aud":"infrapilot-api","exp":9999999999}`))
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
	old := &Verifier{secret: secret, iss: "infrapilot", aud: "infrapilot-api", now: func() time.Time { return time.Now().Add(-2 * time.Hour) }}
	tok, _ := old.Issue(Claims{Sub: "a", Kind: rbac.KindHuman}, time.Hour)
	if _, err := v.Verify(tok); err == nil {
		t.Error("expired token accepted")
	}

	other, _ := NewVerifier(secret, "infrapilot", "someone-else")
	tok, _ = other.Issue(Claims{Sub: "a", Kind: rbac.KindHuman}, time.Hour)
	if _, err := v.Verify(tok); err == nil {
		t.Error("wrong audience accepted")
	}

	other, _ = NewVerifier(secret, "evil", "infrapilot-api")
	tok, _ = other.Issue(Claims{Sub: "a", Kind: rbac.KindHuman}, time.Hour)
	if _, err := v.Verify(tok); err == nil {
		t.Error("wrong issuer accepted")
	}

	other, _ = NewVerifier([]byte("ffffffffffffffffffffffffffffffff"), "infrapilot", "infrapilot-api")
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

// Found by external review: expiry was checked but not how far ahead it is, and
// iat was never checked. A leaked secret could mint tokens valid for decades,
// and a token dated in the future was accepted.
func TestTokenLifetimeIsCappedAndIssuedAtIsChecked(t *testing.T) {
	v := newV(t)
	claims := Claims{Sub: "alice", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.TenantDeveloper}, Tenant: "acme"}

	long, _ := v.Issue(claims, 10*365*24*time.Hour)
	if _, err := v.Verify(long); err == nil {
		t.Error("a 10-year token was accepted")
	}
	atLimit, _ := v.Issue(claims, MaxTTL)
	if _, err := v.Verify(atLimit); err != nil {
		t.Errorf("a token at exactly the maximum lifetime must be fine: %v", err)
	}
	over, _ := v.Issue(claims, MaxTTL+time.Minute)
	if _, err := v.Verify(over); err == nil {
		t.Error("a token just over the maximum lifetime was accepted")
	}
	zero, _ := v.Issue(claims, 0)
	if _, err := v.Verify(zero); err == nil {
		t.Error("a zero-lifetime token was accepted")
	}

	// A token minted by a clock far in the future must not verify now.
	future := newV(t)
	future.now = func() time.Time { return time.Now().Add(6 * time.Hour) }
	ft, _ := future.Issue(claims, time.Hour)
	if _, err := v.Verify(ft); err == nil {
		t.Error("a token issued in the future was accepted")
	}
	// Small clock skew between machines is tolerated.
	skewed := newV(t)
	skewed.now = func() time.Time { return time.Now().Add(20 * time.Second) }
	st, _ := skewed.Issue(claims, time.Hour)
	if _, err := v.Verify(st); err != nil {
		t.Errorf("20s of clock skew must be tolerated: %v", err)
	}
}

func TestEveryIssuedTokenHasAUniqueIDAndTokensWithoutOneAreRejected(t *testing.T) {
	v := newV(t)
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		tok, _ := v.Issue(Claims{Sub: "dana", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.TenantDeveloper}, Tenant: "acme", Envs: rbac.AllEnvs}, time.Hour)
		_, m, err := v.VerifyMeta(tok)
		if err != nil || len(m.Jti) != 32 || seen[m.Jti] {
			t.Fatalf("jti %q err=%v duplicate=%v", m.Jti, err, seen[m.Jti])
		}
		seen[m.Jti] = true
	}
	// a correctly signed token that lacks a jti cannot be individually revoked, so it is refused
	hdr, _ := json.Marshal(map[string]string{"alg": "HS256", "typ": "JWT"})
	c := Claims{Sub: "dana", Kind: rbac.KindHuman, Iss: "infrapilot", Aud: "infrapilot-api", Iat: time.Now().Unix(), Exp: time.Now().Add(time.Hour).Unix()}
	body, _ := json.Marshal(c)
	in := enc.EncodeToString(hdr) + "." + enc.EncodeToString(body)
	if _, err := v.Verify(in + "." + enc.EncodeToString(v.sign(in))); err == nil {
		t.Fatal("a token without a jti was accepted")
	}
}

func TestVerifyMetaReportsWhenTheTokenExpires(t *testing.T) {
	v, err := NewVerifier([]byte("0123456789abcdef0123456789abcdef"), "infrapilot", "infrapilot-api")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := v.Issue(Claims{Sub: "dana", Kind: rbac.KindHuman}, 90*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, m, err := v.VerifyMeta(tok)
	if err != nil || m.Exp.Sub(m.Iat) != 90*time.Minute {
		t.Fatalf("exp-iat = %v, err %v", m.Exp.Sub(m.Iat), err)
	}
}
