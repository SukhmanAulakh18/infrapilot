package auth

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

// OIDC mode: accept RS256 tokens signed by a company identity provider (Okta,
// Entra ID, Keycloak, Auth0, Google Workspace and the like), whose public keys
// come from the provider's JWKS. The verifier still accepts exactly one
// algorithm. What the provider's claims mean here is set by configuration:
// which groups map to which InfraPilot roles, and which claims hold the team.
// A group that is not in the role map grants nothing.

// OIDCConfig says how to read an identity provider's tokens.
type OIDCConfig struct {
	Issuer, Audience string
	SubjectClaim     string               // default "sub"; e.g. "email" for readable audit logs
	RolesClaim       string               // claim holding group names (string or list); default "groups"
	TenantClaim      string               // claim holding the team id; empty: no team
	KindClaim        string               // optional claim saying human, agent or service; default human
	EnvsClaim        string               // optional claim listing dev and prod; empty: DefaultEnvs
	DefaultEnvs      []rbac.Env           // used when EnvsClaim is empty or absent; default dev and prod
	RoleMap          map[string]rbac.Role // group name -> role
	AgentGroups      map[string]bool      // a token in any of these groups is an agent, whatever else it claims
}

// ParseRoleMap reads "group=role,group2=role2". Roles must exist.
func ParseRoleMap(s string) (map[string]rbac.Role, error) {
	out := map[string]rbac.Role{}
	for _, pair := range strings.Split(s, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		i := strings.LastIndex(pair, "=") // group names may contain '='; roles never do
		if i <= 0 {
			return nil, fmt.Errorf("role map entry %q is not group=role", pair)
		}
		group, role := strings.TrimSpace(pair[:i]), rbac.Role(strings.TrimSpace(pair[i+1:]))
		known := false
		for _, r := range rbac.AllRoles {
			known = known || r == role
		}
		if !known {
			return nil, fmt.Errorf("role map: %q is not an InfraPilot role", role)
		}
		out[group] = role
	}
	if len(out) == 0 {
		return nil, errors.New("role map is empty: nobody would get any permission")
	}
	return out, nil
}

// RSAKeySet maps key id -> trusted RSA public key.
type RSAKeySet map[string]*rsa.PublicKey

// minRSABits is the smallest modulus accepted from a key set.
const minRSABits = 2048

// ParseRSAJWKS reads an RFC 7517 key set and keeps its RSA signing keys.
// Other key types are skipped. Every kept key needs a kid.
func ParseRSAJWKS(data []byte) (RSAKeySet, error) {
	var doc struct {
		Keys []struct {
			Kty, Kid, Use, Alg, N, E string
		} `json:"keys"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("jwks: %w", err)
	}
	ks := RSAKeySet{}
	for _, k := range doc.Keys {
		if k.Kty != "RSA" || (k.Use != "" && k.Use != "sig") || (k.Alg != "" && k.Alg != "RS256") {
			continue
		}
		if k.Kid == "" {
			return nil, errors.New("jwks: every key needs a kid")
		}
		nb, err1 := base64.RawURLEncoding.DecodeString(k.N)
		eb, err2 := base64.RawURLEncoding.DecodeString(k.E)
		if err1 != nil || err2 != nil || len(eb) == 0 || len(eb) > 4 {
			return nil, fmt.Errorf("jwks: key %q has an invalid n or e", k.Kid)
		}
		n, e := new(big.Int).SetBytes(nb), int(new(big.Int).SetBytes(eb).Int64())
		if n.BitLen() < minRSABits {
			return nil, fmt.Errorf("jwks: key %q is %d bits, minimum is %d", k.Kid, n.BitLen(), minRSABits)
		}
		if e < 65537 || e%2 == 0 {
			return nil, fmt.Errorf("jwks: key %q has an unsafe exponent", k.Kid)
		}
		if _, dup := ks[k.Kid]; dup {
			return nil, fmt.Errorf("jwks: duplicate kid %q", k.Kid)
		}
		ks[k.Kid] = &rsa.PublicKey{N: n, E: e}
	}
	if len(ks) == 0 {
		return nil, errors.New("jwks: no usable RSA keys")
	}
	return ks, nil
}

// NewOIDCVerifier builds a verify-only RS256 verifier for an identity provider.
func NewOIDCVerifier(ks RSAKeySet, cfg OIDCConfig) (*Verifier, error) {
	if len(ks) == 0 {
		return nil, errors.New("key set is empty")
	}
	if cfg.Issuer == "" || cfg.Audience == "" {
		return nil, errors.New("OIDC needs an issuer and an audience")
	}
	if len(cfg.RoleMap) == 0 {
		return nil, errors.New("OIDC needs a role map")
	}
	if cfg.SubjectClaim == "" {
		cfg.SubjectClaim = "sub"
	}
	if cfg.RolesClaim == "" {
		cfg.RolesClaim = "groups"
	}
	if len(cfg.DefaultEnvs) == 0 {
		cfg.DefaultEnvs = []rbac.Env{rbac.EnvDev, rbac.EnvProd}
	}
	v := &Verifier{alg: "RS256", iss: cfg.Issuer, aud: cfg.Audience, now: time.Now, oidc: &cfg}
	v.rsaKeys.Store(&ks)
	return v, nil
}

// SetRSAKeys atomically replaces the trusted RSA keys; an empty set is refused.
func (v *Verifier) SetRSAKeys(ks RSAKeySet) error {
	if v.alg != "RS256" {
		return errors.New("only an RS256 verifier has an RSA key set")
	}
	if len(ks) == 0 {
		return errors.New("refusing to install an empty key set")
	}
	v.rsaKeys.Store(&ks)
	return nil
}

func (v *Verifier) verifyOIDC(token string) (rbac.Principal, Meta, error) {
	bad := func() (rbac.Principal, Meta, error) { return rbac.Principal{}, Meta{}, ErrInvalidToken }
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return bad()
	}
	hdrB, err := enc.DecodeString(parts[0])
	if err != nil {
		return bad()
	}
	var hdr struct{ Alg, Kid string }
	if json.Unmarshal(hdrB, &hdr) != nil || hdr.Alg != "RS256" || hdr.Kid == "" {
		return bad()
	}
	pub, ok := (*v.rsaKeys.Load())[hdr.Kid]
	sig, err := enc.DecodeString(parts[2])
	if !ok || err != nil {
		return bad()
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig) != nil {
		return bad()
	}
	bodyB, err := enc.DecodeString(parts[1])
	if err != nil {
		return bad()
	}
	var c map[string]json.RawMessage
	if json.Unmarshal(bodyB, &c) != nil {
		return bad()
	}
	cfg, now := v.oidc, v.now()
	str := func(name string) string {
		var s string
		_ = json.Unmarshal(c[name], &s)
		return s
	}
	num := func(name string) (int64, bool) {
		var f float64
		if json.Unmarshal(c[name], &f) != nil || f < 0 || f > 1e12 {
			return 0, false
		}
		return int64(f), true
	}
	if str("iss") != cfg.Issuer || !audienceHas(c["aud"], cfg.Audience) {
		return bad()
	}
	exp, ok1 := num("exp")
	iat, ok2 := num("iat")
	if !ok1 || !ok2 || now.Unix() >= exp || exp <= iat || time.Duration(exp-iat)*time.Second > MaxTTL ||
		time.Unix(iat, 0).After(now.Add(clockSkew)) {
		return bad()
	}
	if nbf, ok := num("nbf"); ok && time.Unix(nbf, 0).After(now.Add(clockSkew)) {
		return bad()
	}
	sub := str(cfg.SubjectClaim)
	if sub == "" || len(sub) > 255 {
		return bad()
	}
	jti := str("jti")
	if jti == "" || len(jti) > 64 { // many providers omit it: derive a stable id from what is signed
		h := sha256.Sum256([]byte(sub + "|" + string(c["iat"]) + "|" + string(c["exp"]) + "|" + hdr.Kid))
		jti = hex.EncodeToString(h[:16])
	}
	p := rbac.Principal{Subject: sub, Kind: rbac.KindHuman, Envs: cfg.DefaultEnvs}
	for _, g := range stringList(c[cfg.RolesClaim]) {
		if r, ok := cfg.RoleMap[g]; ok && !hasRole(p.Roles, r) {
			p.Roles = append(p.Roles, r)
		}
	}
	if cfg.TenantClaim != "" {
		if t := str(cfg.TenantClaim); t != "" {
			if policy.ValidTenantID(t) != nil {
				return bad() // a team id the policy would never accept: fail loudly, not as an empty console
			}
			p.TenantID = t
		}
	}
	if cfg.KindClaim != "" {
		switch k := rbac.Kind(str(cfg.KindClaim)); k {
		case rbac.KindHuman, rbac.KindAgent, rbac.KindService:
			p.Kind = k
		}
	}
	for _, g := range stringList(c[cfg.RolesClaim]) {
		if cfg.AgentGroups[g] {
			p.Kind = rbac.KindAgent // agents propose, humans approve: this wins over a kind claim
		}
	}
	if cfg.EnvsClaim != "" {
		if es := stringList(c[cfg.EnvsClaim]); len(es) > 0 {
			p.Envs = nil
			for _, e := range es {
				if e == string(rbac.EnvDev) || e == string(rbac.EnvProd) {
					p.Envs = append(p.Envs, rbac.Env(e))
				}
			}
		}
	}
	return p, Meta{Jti: jti, Iat: time.Unix(iat, 0), Exp: time.Unix(exp, 0)}, nil
}

func hasRole(rs []rbac.Role, r rbac.Role) bool {
	for _, x := range rs {
		if x == r {
			return true
		}
	}
	return false
}

// audienceHas reports whether aud (a string or a list, per RFC 7519) names want.
func audienceHas(raw json.RawMessage, want string) bool {
	for _, a := range stringList(raw) {
		if a == want {
			return true
		}
	}
	return false
}

// stringList reads a claim that is either one string or a list of strings.
func stringList(raw json.RawMessage) []string {
	var one string
	if json.Unmarshal(raw, &one) == nil && one != "" {
		return []string{one}
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		return many
	}
	return nil
}

// oidcFromEnv builds an RS256 verifier from the INFRAPILOT_OIDC_* settings.
func oidcFromEnv(getenv func(string) string, src string) (*Verifier, error) {
	roleMap, err := ParseRoleMap(getenv("INFRAPILOT_OIDC_ROLE_MAP"))
	if err != nil {
		return nil, fmt.Errorf("INFRAPILOT_OIDC_ROLE_MAP: %w", err)
	}
	cfg := OIDCConfig{
		Issuer: getenv("INFRAPILOT_OIDC_ISSUER"), Audience: getenv("INFRAPILOT_OIDC_AUDIENCE"),
		SubjectClaim: getenv("INFRAPILOT_OIDC_SUBJECT_CLAIM"), RolesClaim: getenv("INFRAPILOT_OIDC_ROLES_CLAIM"),
		TenantClaim: getenv("INFRAPILOT_OIDC_TENANT_CLAIM"), KindClaim: getenv("INFRAPILOT_OIDC_KIND_CLAIM"),
		EnvsClaim: getenv("INFRAPILOT_OIDC_ENVS_CLAIM"), RoleMap: roleMap, AgentGroups: map[string]bool{},
	}
	for _, g := range strings.Split(getenv("INFRAPILOT_OIDC_AGENT_GROUPS"), ",") {
		if g = strings.TrimSpace(g); g != "" {
			cfg.AgentGroups[g] = true
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	data, err := fetchJWKS(ctx, src)
	if err != nil {
		return nil, err
	}
	ks, err := ParseRSAJWKS(data)
	if err != nil {
		return nil, err
	}
	return NewOIDCVerifier(ks, cfg)
}
