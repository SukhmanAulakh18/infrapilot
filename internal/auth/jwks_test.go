package auth

import (
	"context"
	"crypto/ed25519"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func issuerFor(t *testing.T) (*Verifier, ed25519.PublicKey) {
	t.Helper()
	pub, priv := keys(t)
	v, err := NewEdIssuer(priv, "infrapilot", "infrapilot-api")
	if err != nil {
		t.Fatal(err)
	}
	return v, pub
}

func TestRotationOverlapThenRevocation(t *testing.T) {
	oldIss, oldPub := issuerFor(t)
	newIss, newPub := issuerFor(t)
	oldTok, _ := oldIss.Issue(dev, time.Hour)
	newTok, _ := newIss.Issue(dev, time.Hour)

	srv, err := NewJWKSVerifier(KeySet{KeyID(oldPub): oldPub}, "infrapilot", "infrapilot-api")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.Verify(oldTok); err != nil {
		t.Fatalf("old key before rotation: %v", err)
	}
	if _, err := srv.Verify(newTok); err == nil {
		t.Fatal("a key not yet published must not verify")
	}

	// publish the new key alongside the old: tokens signed by either work
	_ = srv.SetKeys(KeySet{KeyID(oldPub): oldPub, KeyID(newPub): newPub})
	for name, tok := range map[string]string{"old": oldTok, "new": newTok} {
		if _, err := srv.Verify(tok); err != nil {
			t.Errorf("%s token during overlap: %v", name, err)
		}
	}
	// retire the old key: its tokens stop verifying, the new key's keep working
	_ = srv.SetKeys(KeySet{KeyID(newPub): newPub})
	if _, err := srv.Verify(oldTok); err == nil {
		t.Error("revoked key still verifies")
	}
	if _, err := srv.Verify(newTok); err != nil {
		t.Errorf("new key after retiring old: %v", err)
	}
}

func TestKidCannotBeUsedToPickAWrongKey(t *testing.T) {
	a, aPub := issuerFor(t)
	_, bPub := issuerFor(t)
	srv, _ := NewJWKSVerifier(KeySet{KeyID(aPub): aPub, KeyID(bPub): bPub}, "infrapilot", "infrapilot-api")
	tok, _ := a.Issue(dev, time.Hour)
	if _, err := srv.Verify(tok); err != nil {
		t.Fatal(err)
	}
	// a token whose header names key B but is signed by key A must fail
	a.kid = KeyID(bPub)
	forged, _ := a.Issue(dev, time.Hour)
	if _, err := srv.Verify(forged); err == nil {
		t.Fatal("token naming one key but signed by another was accepted")
	}
}

func TestTokenWithoutKidOnlyWorksWithASingleKey(t *testing.T) {
	iss, pub := issuerFor(t)
	iss.kid = ""
	tok, _ := iss.Issue(dev, time.Hour)
	one, _ := NewJWKSVerifier(KeySet{"k1": pub}, "infrapilot", "infrapilot-api")
	if _, err := one.Verify(tok); err != nil {
		t.Fatalf("single key: %v", err)
	}
	_, other := issuerFor(t)
	two, _ := NewJWKSVerifier(KeySet{"k1": pub, "k2": other}, "infrapilot", "infrapilot-api")
	if _, err := two.Verify(tok); err == nil {
		t.Fatal("a kid-less token is ambiguous with two keys and must be rejected")
	}
}

func TestSetKeysRefusesEmptyAndWrongMode(t *testing.T) {
	_, pub := issuerFor(t)
	v, _ := NewEdVerifier(pub, "i", "a")
	if v.SetKeys(KeySet{}) == nil {
		t.Error("empty key set installed")
	}
	if newV(t).SetKeys(KeySet{"k": pub}) == nil {
		t.Error("HS256 verifier accepted a key set")
	}
}

func TestParseJWKS(t *testing.T) {
	_, pub := issuerFor(t)
	good := JWKS(KeySet{"k1": pub})
	ks, err := ParseJWKS(good)
	if err != nil || len(ks) != 1 || string(ks["k1"]) != string(pub) {
		t.Fatalf("%v %v", ks, err)
	}
	// non-Ed25519 keys (an IdP's RSA keys) are skipped, not trusted
	for name, doc := range map[string]string{
		"not json":       `nope`,
		"no keys":        `{"keys":[]}`,
		"only rsa":       `{"keys":[{"kty":"RSA","kid":"r","n":"AQAB","e":"AQAB"}]}`,
		"missing kid":    `{"keys":[{"kty":"OKP","crv":"Ed25519","x":"` + b64(pub) + `"}]}`,
		"short x":        `{"keys":[{"kty":"OKP","crv":"Ed25519","kid":"k","x":"AAAA"}]}`,
		"duplicate kid":  `{"keys":[{"kty":"OKP","crv":"Ed25519","kid":"k","x":"` + b64(pub) + `"},{"kty":"OKP","crv":"Ed25519","kid":"k","x":"` + b64(pub) + `"}]}`,
		"wrong curve":    `{"keys":[{"kty":"OKP","crv":"X25519","kid":"k","x":"` + b64(pub) + `"}]}`,
		"encryption key": `{"keys":[{"kty":"OKP","crv":"Ed25519","use":"enc","kid":"k","x":"` + b64(pub) + `"}]}`,
	} {
		if _, err := ParseJWKS([]byte(doc)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	ok := `{"keys":[{"kty":"RSA","kid":"r","n":"AQAB","e":"AQAB"},{"kty":"OKP","crv":"Ed25519","kid":"k","x":"` + b64(pub) + `"}]}`
	if ks, err := ParseJWKS([]byte(ok)); err != nil || len(ks) != 1 {
		t.Fatalf("rsa alongside ed25519: %v %v", ks, err)
	}
}

func b64(b []byte) string { return enc.EncodeToString(b) }

func TestLoadJWKSFromFileAndURL(t *testing.T) {
	_, pub := issuerFor(t)
	doc := JWKS(KeySet{"k1": pub})
	f := filepath.Join(t.TempDir(), "jwks.json")
	_ = os.WriteFile(f, doc, 0o600)
	if ks, err := LoadJWKS(context.Background(), f); err != nil || len(ks) != 1 {
		t.Fatalf("file: %v", err)
	}
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(doc) }))
	defer h.Close()
	if ks, err := LoadJWKS(context.Background(), h.URL); err != nil || len(ks) != 1 {
		t.Fatalf("url: %v", err)
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	defer bad.Close()
	if _, err := LoadJWKS(context.Background(), bad.URL); err == nil {
		t.Error("a 500 must be an error")
	}
	if _, err := LoadJWKS(context.Background(), filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("missing file must be an error")
	}
}

// The watcher picks up a rotated key set, and a broken source keeps the last
// good keys instead of locking everyone out.
func TestWatcherRotatesAndKeepsLastGoodKeysOnFailure(t *testing.T) {
	aIss, aPub := issuerFor(t)
	bIss, bPub := issuerFor(t)
	var phase atomic.Int32 // 0: A only, 1: B only, 2: broken
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch phase.Load() {
		case 0:
			w.Write(JWKS(KeySet{KeyID(aPub): aPub}))
		case 1:
			w.Write(JWKS(KeySet{KeyID(bPub): bPub}))
		default:
			w.WriteHeader(503)
		}
	}))
	defer h.Close()
	ks, _ := LoadJWKS(context.Background(), h.URL)
	srv, _ := NewJWKSVerifier(ks, "infrapilot", "infrapilot-api")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go WatchJWKS(ctx, srv, h.URL, 20*time.Millisecond, slog.New(slog.NewTextHandler(io.Discard, nil)))

	aTok, _ := aIss.Issue(dev, time.Hour)
	bTok, _ := bIss.Issue(dev, time.Hour)
	waitFor := func(what string, cond func() bool) {
		t.Helper()
		for i := 0; i < 200; i++ {
			if cond() {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", what)
	}
	if _, err := srv.Verify(aTok); err != nil {
		t.Fatal(err)
	}
	phase.Store(1)
	waitFor("rotation to key B", func() bool { _, err := srv.Verify(bTok); return err == nil })
	if _, err := srv.Verify(aTok); err == nil {
		t.Error("retired key A still verifies after refresh")
	}
	phase.Store(2) // source breaks: keep B
	time.Sleep(120 * time.Millisecond)
	if _, err := srv.Verify(bTok); err != nil {
		t.Errorf("a failed refresh must keep the last good keys: %v", err)
	}
}

func TestFromEnvJWKSAndExclusivity(t *testing.T) {
	_, pub := issuerFor(t)
	f := filepath.Join(t.TempDir(), "jwks.json")
	_ = os.WriteFile(f, JWKS(KeySet{"k1": pub}), 0o600)
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	v, err := FromEnv(env(map[string]string{"INFRAPILOT_JWKS": f}), "infrapilot", "infrapilot-api")
	if err != nil || v.alg != "EdDSA" {
		t.Fatalf("%v", err)
	}
	if _, err := FromEnv(env(map[string]string{"INFRAPILOT_JWKS": f, "INFRAPILOT_SECRET": string(secret)}), "i", "a"); err == nil {
		t.Error("jwks plus secret accepted")
	}
	if _, err := FromEnv(env(map[string]string{"INFRAPILOT_JWKS": filepath.Join(t.TempDir(), "nope")}), "i", "a"); err == nil {
		t.Error("unreadable jwks must fail startup, not start with no keys")
	}
}

// A token must name a key the server trusts. Even if the signature would verify
// under some trusted key, an unlisted kid is rejected, so there is no fallback
// "try every key" path for an attacker to exploit.
func TestUnknownKidIsRejectedEvenIfSignatureWouldVerify(t *testing.T) {
	iss, pub := issuerFor(t)
	srv, _ := NewJWKSVerifier(KeySet{KeyID(pub): pub}, "infrapilot", "infrapilot-api")
	iss.kid = "not-a-listed-key"
	tok, _ := iss.Issue(dev, time.Hour)
	if _, err := srv.Verify(tok); err == nil {
		t.Fatal("token with an unlisted kid accepted")
	}
}

func TestRemoteKeySetsMustUseHTTPS(t *testing.T) {
	for _, u := range []string{"http://idp.example.com/keys", "http://10.0.0.5/keys", "http://idp.example.com:8080/jwks.json"} {
		if _, err := fetchJWKS(t.Context(), u); err == nil || !strings.Contains(err.Error(), "https") {
			t.Errorf("%s: want a refusal about https, got %v", u, err)
		}
	}
	// A redirect from a good address to plain http elsewhere must be refused.
	next, _ := http.NewRequest(http.MethodGet, "http://idp.example.com/keys", nil)
	if err := jwksClient().CheckRedirect(next, nil); err == nil {
		t.Error("a redirect to plain http on another host must be refused")
	}
}
