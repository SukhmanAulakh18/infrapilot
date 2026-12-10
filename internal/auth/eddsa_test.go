package auth

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

func keys(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

var dev = Claims{Sub: "dana", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.TenantDeveloper}, Tenant: "acme", Envs: rbac.AllEnvs}

func TestEdDSARoundTripAndVerifyOnlyCannotIssue(t *testing.T) {
	pub, priv := keys(t)
	issuer, _ := NewEdIssuer(priv, "infrapilot", "infrapilot-api")
	server, _ := NewEdVerifier(pub, "infrapilot", "infrapilot-api")

	tok, err := issuer.Issue(dev, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	p, err := server.Verify(tok)
	if err != nil || p.Subject != "dana" || p.TenantID != "acme" {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := server.Issue(dev, time.Hour); err != ErrNoSigningKey {
		t.Fatalf("a verify-only verifier must not be able to mint tokens: %v", err)
	}
}

// The classic attack: the public key is, by definition, public. If a verifier
// accepted HS256 too, an attacker could sign a token with HMAC using the public
// key bytes as the secret.
func TestAlgorithmConfusionIsRejected(t *testing.T) {
	pub, _ := keys(t)
	server, _ := NewEdVerifier(pub, "infrapilot", "infrapilot-api")

	hdr, _ := json.Marshal(map[string]string{"alg": "HS256", "typ": "JWT"})
	c := dev
	c.Iss, c.Aud, c.Iat, c.Exp = "infrapilot", "infrapilot-api", time.Now().Unix(), time.Now().Add(time.Hour).Unix()
	body, _ := json.Marshal(c)
	in := enc.EncodeToString(hdr) + "." + enc.EncodeToString(body)
	m := hmac.New(sha256.New, pub) // the attacker only needs the PUBLIC key
	m.Write([]byte(in))
	forged := in + "." + enc.EncodeToString(m.Sum(nil))
	if _, err := server.Verify(forged); err == nil {
		t.Fatal("HS256 token signed with the public key was accepted by an EdDSA verifier")
	}
}

func TestEachModeRejectsTheOthersTokens(t *testing.T) {
	pub, priv := keys(t)
	ed, _ := NewEdIssuer(priv, "infrapilot", "infrapilot-api")
	hs := newV(t)
	edTok, _ := ed.Issue(dev, time.Hour)
	hsTok, _ := hs.Issue(dev, time.Hour)
	if _, err := hs.Verify(edTok); err == nil {
		t.Error("HS256 verifier accepted an EdDSA token")
	}
	srv, _ := NewEdVerifier(pub, "infrapilot", "infrapilot-api")
	if _, err := srv.Verify(hsTok); err == nil {
		t.Error("EdDSA verifier accepted an HS256 token")
	}
}

func TestEdDSAWrongKeyTamperingAndBadSignatures(t *testing.T) {
	_, priv := keys(t)
	otherPub, _ := keys(t)
	issuer, _ := NewEdIssuer(priv, "infrapilot", "infrapilot-api")
	other, _ := NewEdVerifier(otherPub, "infrapilot", "infrapilot-api")
	tok, _ := issuer.Issue(dev, time.Hour)

	if _, err := other.Verify(tok); err == nil {
		t.Error("token verified under a different public key")
	}
	parts := strings.Split(tok, ".")
	evil := dev
	evil.Roles = []rbac.Role{rbac.Admin}
	body, _ := json.Marshal(evil)
	if _, err := issuer.Verify(parts[0] + "." + enc.EncodeToString(body) + "." + parts[2]); err == nil {
		t.Error("tampered claims accepted")
	}
	for _, sig := range []string{"", "AAAA", enc.EncodeToString(make([]byte, 64)), enc.EncodeToString(make([]byte, 65))} {
		if _, err := issuer.Verify(parts[0] + "." + parts[1] + "." + sig); err == nil {
			t.Errorf("signature %q accepted", sig)
		}
	}
	// lifetime rules apply in this mode too
	long, _ := issuer.Issue(dev, 10*365*24*time.Hour)
	if _, err := issuer.Verify(long); err == nil {
		t.Error("a 10-year EdDSA token was accepted")
	}
}

func TestKeyLengthsAreChecked(t *testing.T) {
	if _, err := NewEdVerifier(make([]byte, 5), "i", "a"); err == nil {
		t.Error("short public key accepted")
	}
	if _, err := NewEdIssuer(make([]byte, 5), "i", "a"); err == nil {
		t.Error("short private key accepted")
	}
}

func TestFromEnvSelectionAndAmbiguity(t *testing.T) {
	pub, priv, err := GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

	v, err := FromEnv(env(map[string]string{"INFRAPILOT_PUBLIC_KEY": pub}), "infrapilot", "infrapilot-api")
	if err != nil || v.alg != "EdDSA" {
		t.Fatalf("%v", err)
	}
	privRaw, _ := base64.StdEncoding.DecodeString(priv)
	iss, _ := NewEdIssuer(privRaw, "infrapilot", "infrapilot-api")
	tok, _ := iss.Issue(dev, time.Hour)
	if _, err := v.Verify(tok); err != nil {
		t.Fatalf("server built from the public key must accept the issuer's token: %v", err)
	}
	if v, err := FromEnv(env(map[string]string{"INFRAPILOT_SECRET": string(secret)}), "infrapilot", "infrapilot-api"); err != nil || v.alg != "HS256" {
		t.Fatalf("hs256 selection: %v", err)
	}
	for name, m := range map[string]map[string]string{
		"both set":        {"INFRAPILOT_PUBLIC_KEY": pub, "INFRAPILOT_SECRET": string(secret)},
		"neither set":     {},
		"bad base64":      {"INFRAPILOT_PUBLIC_KEY": "!!!"},
		"short pub key":   {"INFRAPILOT_PUBLIC_KEY": base64.StdEncoding.EncodeToString([]byte("tiny"))},
		"short hs secret": {"INFRAPILOT_SECRET": "short"},
	} {
		if _, err := FromEnv(env(m), "infrapilot", "infrapilot-api"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
