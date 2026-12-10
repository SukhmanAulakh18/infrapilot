// Package auth issues and verifies JWTs using only the standard library.
//
// Two modes, never both at once on one Verifier:
//   - HS256 with a shared secret: simple, for development. Anyone holding the
//     secret can mint any identity.
//   - EdDSA (Ed25519): the server holds only the PUBLIC key, so a leaked server
//     configuration cannot mint tokens. The private key stays with whatever
//     issues tokens (an identity provider, or the dev token tool).
//
// A Verifier accepts exactly the algorithm it was built for. Accepting several
// is the classic algorithm-confusion attack (an attacker signs an HS256 token
// using the public key as the HMAC secret).
package auth

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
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
	alg    string // "HS256" or "EdDSA": the only algorithm this verifier accepts
	secret []byte
	pub    ed25519.PublicKey
	priv   ed25519.PrivateKey // nil for a verify-only verifier
	iss    string
	aud    string
	now    func() time.Time
}

// ErrNoSigningKey is returned by Issue on a verify-only verifier.
var ErrNoSigningKey = errors.New("this verifier has no signing key")

func NewVerifier(secret []byte, iss, aud string) (*Verifier, error) {
	if len(secret) < MinSecretLen {
		return nil, fmt.Errorf("secret must be at least %d bytes", MinSecretLen)
	}
	return &Verifier{alg: "HS256", secret: secret, iss: iss, aud: aud, now: time.Now}, nil
}

// NewEdVerifier builds a verify-only verifier from a public key.
func NewEdVerifier(pub ed25519.PublicKey, iss, aud string) (*Verifier, error) {
	if len(pub) != ed25519.PublicKeySize {
		return nil, errors.New("invalid Ed25519 public key length")
	}
	return &Verifier{alg: "EdDSA", pub: pub, iss: iss, aud: aud, now: time.Now}, nil
}

// NewEdIssuer builds a verifier that can also issue, from a private key.
func NewEdIssuer(priv ed25519.PrivateKey, iss, aud string) (*Verifier, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, errors.New("invalid Ed25519 private key length")
	}
	v, err := NewEdVerifier(priv.Public().(ed25519.PublicKey), iss, aud)
	if err != nil {
		return nil, err
	}
	v.priv = priv
	return v, nil
}

// GenerateKeyPair returns base64 (standard) encodings suitable for the
// INFRAPILOT_PUBLIC_KEY and INFRAPILOT_PRIVATE_KEY environment variables.
func GenerateKeyPair() (pub, priv string, err error) {
	pk, sk, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	return base64.StdEncoding.EncodeToString(pk), base64.StdEncoding.EncodeToString(sk), nil
}

// FromEnv builds the verifier every binary uses. INFRAPILOT_PUBLIC_KEY selects
// EdDSA (verify only); INFRAPILOT_SECRET selects HS256. Setting both is an error:
// an ambiguous configuration is how algorithm confusion starts.
func FromEnv(getenv func(string) string, iss, aud string) (*Verifier, error) {
	pub, secret := getenv("INFRAPILOT_PUBLIC_KEY"), getenv("INFRAPILOT_SECRET")
	switch {
	case pub != "" && secret != "":
		return nil, errors.New("set either INFRAPILOT_PUBLIC_KEY or INFRAPILOT_SECRET, not both")
	case pub != "":
		raw, err := base64.StdEncoding.DecodeString(pub)
		if err != nil {
			return nil, errors.New("INFRAPILOT_PUBLIC_KEY is not valid base64")
		}
		return NewEdVerifier(raw, iss, aud)
	case secret != "":
		return NewVerifier([]byte(secret), iss, aud)
	}
	return nil, errors.New("set INFRAPILOT_PUBLIC_KEY (recommended) or INFRAPILOT_SECRET")
}

var enc = base64.RawURLEncoding

func (v *Verifier) sign(signingInput string) []byte {
	if v.alg == "EdDSA" {
		return ed25519.Sign(v.priv, []byte(signingInput))
	}
	m := hmac.New(sha256.New, v.secret)
	m.Write([]byte(signingInput))
	return m.Sum(nil)
}

// validSig checks a signature without leaking timing information.
func (v *Verifier) validSig(signingInput string, sig []byte) bool {
	if v.alg == "EdDSA" {
		return len(sig) == ed25519.SignatureSize && ed25519.Verify(v.pub, []byte(signingInput), sig)
	}
	return hmac.Equal(sig, v.sign(signingInput))
}

// Issue signs claims (iss/aud/iat are filled in by the verifier).
func (v *Verifier) Issue(c Claims, ttl time.Duration) (string, error) {
	if v.alg == "EdDSA" && v.priv == nil {
		return "", ErrNoSigningKey
	}
	c.Iss, c.Aud = v.iss, v.aud
	c.Iat = v.now().Unix()
	c.Exp = v.now().Add(ttl).Unix()
	hdr, _ := json.Marshal(map[string]string{"alg": v.alg, "typ": "JWT"})
	body, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	in := enc.EncodeToString(hdr) + "." + enc.EncodeToString(body)
	return in + "." + enc.EncodeToString(v.sign(in)), nil
}

// Verify checks structure, algorithm (only the one this verifier was built for;
// "none" and every other value rejected),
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
	if json.Unmarshal(hdrB, &hdr) != nil || hdr.Alg != v.alg {
		return rbac.Principal{}, ErrInvalidToken
	}
	sig, err := enc.DecodeString(parts[2])
	if err != nil || !v.validSig(parts[0]+"."+parts[1], sig) {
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
