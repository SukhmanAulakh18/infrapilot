package auth

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// KeySet maps key id -> trusted Ed25519 public key. Rotation means publishing a
// new key while the old one is still listed (so tokens signed before the switch
// keep working until they expire), then removing the old one. Revocation is
// removing a key: its tokens stop verifying at the next refresh.
type KeySet map[string]ed25519.PublicKey

// KeyID is a short stable identifier derived from the public key itself.
func KeyID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:8])
}

func (ks *KeySet) lookup(kid string) (ed25519.PublicKey, bool) {
	if ks == nil {
		return nil, false
	}
	if kid == "" { // legacy token without kid: only unambiguous with a single key
		if len(*ks) == 1 {
			return ks.only(), true
		}
		return nil, false
	}
	k, ok := (*ks)[kid]
	return k, ok
}

func (ks *KeySet) only() ed25519.PublicKey {
	for _, k := range *ks {
		return k
	}
	return nil
}

type jwk struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Kid string `json:"kid"`
	Use string `json:"use"`
}

// ParseJWKS reads an RFC 7517 key set holding RFC 8037 Ed25519 keys
// ({"kty":"OKP","crv":"Ed25519","x":...,"kid":...}). Keys of other types (an
// identity provider may also publish RSA keys) are skipped, never trusted. Every
// accepted key needs a kid, so tokens always name the key that signed them.
func ParseJWKS(data []byte) (KeySet, error) {
	var doc struct {
		Keys []jwk `json:"keys"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("jwks: %w", err)
	}
	ks := KeySet{}
	for _, k := range doc.Keys {
		if k.Kty != "OKP" || k.Crv != "Ed25519" || (k.Use != "" && k.Use != "sig") {
			continue
		}
		raw, err := base64.RawURLEncoding.DecodeString(k.X)
		if err != nil || len(raw) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("jwks: key %q has an invalid x value", k.Kid)
		}
		if k.Kid == "" {
			return nil, errors.New("jwks: every key needs a kid")
		}
		if _, dup := ks[k.Kid]; dup {
			return nil, fmt.Errorf("jwks: duplicate kid %q", k.Kid)
		}
		ks[k.Kid] = ed25519.PublicKey(raw)
	}
	if len(ks) == 0 {
		return nil, errors.New("jwks: no usable Ed25519 keys")
	}
	return ks, nil
}

// JWKS renders a key set as JSON, e.g. for the token tool or for tests.
func JWKS(ks KeySet) []byte {
	var out []jwk
	for kid, pub := range ks {
		out = append(out, jwk{Kty: "OKP", Crv: "Ed25519", X: base64.RawURLEncoding.EncodeToString(pub), Kid: kid, Use: "sig"})
	}
	b, _ := json.MarshalIndent(map[string]any{"keys": out}, "", "  ")
	return b
}

// LoadJWKS reads a key set from a file path or an https/http URL.
func LoadJWKS(ctx context.Context, src string) (KeySet, error) {
	data, err := fetchJWKS(ctx, src)
	if err != nil {
		return nil, err
	}
	return ParseJWKS(data)
}

// fetchJWKS reads the raw key set document from a file path or an http(s) URL.
func fetchJWKS(ctx context.Context, src string) ([]byte, error) {
	var data []byte
	if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
		if err := requireSecureURL(src); err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
		if err != nil {
			return nil, err
		}
		resp, err := jwksClient().Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("jwks: %s returned %d", src, resp.StatusCode)
		}
		if data, err = io.ReadAll(io.LimitReader(resp.Body, 1<<20)); err != nil {
			return nil, err
		}
	} else {
		var err error
		if data, err = os.ReadFile(src); err != nil {
			return nil, err
		}
	}
	return data, nil
}

// Reload re-reads the key set from src and swaps it in (EdDSA or RS256).
func (v *Verifier) Reload(ctx context.Context, src string) error {
	data, err := fetchJWKS(ctx, src)
	if err != nil {
		return err
	}
	if v.alg == "RS256" {
		ks, err := ParseRSAJWKS(data)
		if err != nil {
			return err
		}
		return v.SetRSAKeys(ks)
	}
	ks, err := ParseJWKS(data)
	if err != nil {
		return err
	}
	return v.SetKeys(ks)
}

// WatchJWKS refreshes v's keys from src every interval until ctx ends. A failed
// refresh keeps the last good keys (a flaky identity provider must not log
// everyone out) and logs loudly; the cost is that a revocation is delayed while
// the source is unreachable, bounded by the 24 hour token cap.
func WatchJWKS(ctx context.Context, v *Verifier, src string, interval time.Duration, log *slog.Logger) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := v.Reload(ctx, src); err != nil {
			log.Error("JWKS refresh failed; keeping previous keys", "source", src, "err", err)
		}
	}
}

// requireSecureURL allows https, and http only to this machine (tests, a local
// sidecar). Keys fetched over plain http could be swapped by anyone on the path,
// and whoever controls the keys can forge a token with any role.
func requireSecureURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if u.Scheme == "https" {
		return nil
	}
	switch u.Hostname() {
	case "localhost", "127.0.0.1", "::1":
		return nil
	}
	return fmt.Errorf("jwks: %s must use https", raw)
}

// jwksClient follows redirects only to https (or this machine).
func jwksClient() *http.Client {
	return &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(r *http.Request, _ []*http.Request) error {
		return requireSecureURL(r.URL.String())
	}}
}
