package httpapi

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/auth"
	"github.com/SukhmanAulakh18/infrapilot/internal/ratelimit"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
	"github.com/SukhmanAulakh18/infrapilot/internal/service"
)

// A person signed in through a company identity provider: the API accepts the
// provider's RS256 token and turns its groups into roles, nothing more.
func TestAPIAcceptsAProviderTokenAndOnlyMappedGroupsBecomeRoles(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	jwks, _ := json.Marshal(map[string]any{"keys": []map[string]string{{"kty": "RSA", "kid": "k1", "use": "sig",
		"n": b64(key.PublicKey.N.Bytes()), "e": b64(big.NewInt(int64(key.PublicKey.E)).Bytes())}}})
	ks, err := auth.ParseRSAJWKS(jwks)
	if err != nil {
		t.Fatal(err)
	}
	v, err := auth.NewOIDCVerifier(ks, auth.OIDCConfig{Issuer: "https://idp.example/", Audience: "infrapilot", TenantClaim: "team",
		RoleMap: map[string]rbac.Role{"devs": rbac.TenantDeveloper}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(service.New(map[string]string{"acme": "B"}, time.Hour), v, ratelimit.NewMemory(1000, 1000)))
	t.Cleanup(srv.Close)
	e := &env{t, srv, nil}

	mint := func(groups []string) string {
		now := time.Now().Unix()
		h, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": "k1"})
		c, _ := json.Marshal(map[string]any{"iss": "https://idp.example/", "aud": []string{"infrapilot"}, "sub": "dana@example.com",
			"iat": now, "exp": now + 600, "groups": groups, "team": "acme"})
		in := b64(h) + "." + b64(c)
		sum := sha256.Sum256([]byte(in))
		sig, _ := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
		return in + "." + b64(sig)
	}
	code, body := e.raw("GET", "/v1/me", mint([]string{"devs", "all-staff"}))
	var me struct {
		Subject string   `json:"subject"`
		Roles   []string `json:"roles"`
		Tenant  string   `json:"tenant"`
	}
	_ = json.Unmarshal(body, &me)
	if code != 200 || me.Subject != "dana@example.com" || len(me.Roles) != 1 || me.Roles[0] != "tenant-developer" || me.Tenant != "acme" {
		t.Fatalf("me: %d %s", code, body)
	}
	if c, _ := e.raw("GET", "/v1/requests", mint([]string{"all-staff"})); c != 200 {
		t.Fatalf("a signed-in person without roles may call the API but sees nothing: %d", c)
	}
	if c, _ := e.raw("GET", "/v1/me", mint([]string{"devs"})+"x"); c != 401 {
		t.Fatalf("a damaged token must be refused: %d", c)
	}
}
