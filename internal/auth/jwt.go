// Package auth issues and verifies HS256 JWTs using only the standard
// library. Prototype identity: a shared secret stands in for an OIDC IdP
// (production design: RS256 via JWKS, see SECURITY.md).
package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

const MinSecretLen = 32

var ErrInvalidToken = errors.New("invalid token")

// MaxTTL is the longest lifetime a token may have (exp - iat). A leaked
// signing secret would otherwise allow tokens valid for decades.
const MaxTTL = 24 * time.Hour

// clockSkew is how far in the future an iat may be to tolerate unsynced clocks.
const clockSkew = time.Minute

type Claims struct {
	Sub    string      `json:"sub"`
	Kind   rbac.Kind   `json:"kind"`
	Roles  []rbac.Role `json:"roles"`
	Tenant string      `json:"tenant,omitempty"`
	Envs   []rbac.Env  `json:"envs,omitempty"`
	Iss    string      `json:"iss"`
	Aud    string      `json:"aud"`
	Iat    int64       `json:"iat"`
	Exp    int64       `json:"exp"`
}

type Verifier struct {
	secret []byte
	iss    string
	aud    string
	now    func() time.Time
}

func NewVerifier(secret []byte, iss, aud string) (*Verifier, error) {
	if len(secret) < MinSecretLen {
		return nil, fmt.Errorf("secret must be at least %d bytes", MinSecretLen)
	}
	return &Verifier{secret: secret, iss: iss, aud: aud, now: time.Now}, nil
}

var enc = base64.RawURLEncoding

func (v *Verifier) sign(signingInput string) []byte {
	m := hmac.New(sha256.New, v.secret)
	m.Write([]byte(signingInput))
	return m.Sum(nil)
}

// Issue signs claims (iss/aud/iat are filled in by the verifier).
func (v *Verifier) Issue(c Claims, ttl time.Duration) (string, error) {
	c.Iss, c.Aud = v.iss, v.aud
	c.Iat = v.now().Unix()
	c.Exp = v.now().Add(ttl).Unix()
	hdr, _ := json.Marshal(map[string]string{"alg": "HS256", "typ": "JWT"})
	body, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	in := enc.EncodeToString(hdr) + "." + enc.EncodeToString(body)
	return in + "." + enc.EncodeToString(v.sign(in)), nil
}

// Verify checks structure, algorithm (HS256 only; "none" rejected),
// signature in constant time, expiry, issuer and audience, then maps
// the claims to a Principal.
func (v *Verifier) Verify(token string) (rbac.Principal, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return rbac.Principal{}, ErrInvalidToken
	}
	hdrB, err := enc.DecodeString(parts[0])
	if err != nil {
		return rbac.Principal{}, ErrInvalidToken
	}
	var hdr struct {
		Alg string `json:"alg"`
	}
	if json.Unmarshal(hdrB, &hdr) != nil || hdr.Alg != "HS256" {
		return rbac.Principal{}, ErrInvalidToken
	}
	sig, err := enc.DecodeString(parts[2])
	if err != nil || !hmac.Equal(sig, v.sign(parts[0]+"."+parts[1])) {
		return rbac.Principal{}, ErrInvalidToken
	}
	bodyB, err := enc.DecodeString(parts[1])
	if err != nil {
		return rbac.Principal{}, ErrInvalidToken
	}
	var c Claims
	if json.Unmarshal(bodyB, &c) != nil {
		return rbac.Principal{}, ErrInvalidToken
	}
	if c.Sub == "" || c.Iss != v.iss || c.Aud != v.aud || v.now().Unix() >= c.Exp {
		return rbac.Principal{}, ErrInvalidToken
	}
	// Lifetime and issue-time sanity: exp must be after iat, the span must not
	// exceed MaxTTL, and iat may not lie in the future beyond clock skew.
	if c.Exp <= c.Iat || time.Duration(c.Exp-c.Iat)*time.Second > MaxTTL ||
		time.Unix(c.Iat, 0).After(v.now().Add(clockSkew)) {
		return rbac.Principal{}, ErrInvalidToken
	}
	switch c.Kind {
	case rbac.KindHuman, rbac.KindAgent, rbac.KindService:
	default:
		return rbac.Principal{}, ErrInvalidToken
	}
	return rbac.Principal{Subject: c.Sub, Kind: c.Kind, Roles: c.Roles, TenantID: c.Tenant, Envs: c.Envs}, nil
}
