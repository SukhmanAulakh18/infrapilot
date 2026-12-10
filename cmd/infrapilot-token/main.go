// Command infrapilot-token mints a signed API token for LOCAL DEVELOPMENT and
// demos. It needs the same INFRAPILOT_SECRET as the server, so anyone who can
// run it can already forge any identity: never ship it or its secret to
// production, where tokens must come from an identity provider.
//
// Preferred (EdDSA): the server needs only the public key.
//
//	go run ./cmd/infrapilot-token -keygen          # prints a key pair
//	export INFRAPILOT_PRIVATE_KEY=...              # for this tool only
//	export INFRAPILOT_PUBLIC_KEY=...               # for the server
//	TOKEN=$(go run ./cmd/infrapilot-token -sub dana -roles tenant-developer -tenant acme)
//
// Simple (HS256): export the same INFRAPILOT_SECRET for tool and server.
package main

import (
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/auth"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

func main() { os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr)) }

func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("infrapilot-token", flag.ContinueOnError)
	fs.SetOutput(stderr)
	jwks := fs.Bool("jwks", false, "print the JWKS entry for INFRAPILOT_PRIVATE_KEY and exit")
	keygen := fs.Bool("keygen", false, "generate an Ed25519 key pair and exit")
	sub := fs.String("sub", "", "subject (who the token is for), required")
	kind := fs.String("kind", "human", "human | agent | service")
	roles := fs.String("roles", "", "comma-separated roles, e.g. tenant-developer")
	tenant := fs.String("tenant", "", "tenant id (empty for platform-wide roles)")
	envs := fs.String("envs", "dev,prod", "comma-separated environments the token may use")
	ttl := fs.Duration("ttl", time.Hour, "lifetime; at most "+auth.MaxTTL.String())
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *keygen {
		pub, priv, err := auth.GenerateKeyPair()
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprintf(stdout, "INFRAPILOT_PUBLIC_KEY=%s\nINFRAPILOT_PRIVATE_KEY=%s\n", pub, priv)
		fmt.Fprintln(stderr, "give the PUBLIC key to the server; keep the PRIVATE key with whatever issues tokens")
		return 0
	}
	if *jwks {
		v, err := issuer(getenv)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		ks, ok := v.PublicKeys()
		if !ok {
			fmt.Fprintln(stderr, "-jwks needs INFRAPILOT_PRIVATE_KEY (Ed25519)")
			return 1
		}
		fmt.Fprintln(stdout, string(auth.JWKS(ks)))
		return 0
	}
	if *sub == "" {
		fmt.Fprintln(stderr, "-sub is required")
		return 2
	}
	if *ttl <= 0 || *ttl > auth.MaxTTL {
		fmt.Fprintf(stderr, "-ttl must be between 1s and %s\n", auth.MaxTTL)
		return 2
	}
	v, err := issuer(getenv)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	c := auth.Claims{Sub: *sub, Kind: rbac.Kind(*kind), Tenant: *tenant}
	for _, r := range split(*roles) {
		c.Roles = append(c.Roles, rbac.Role(r))
	}
	for _, e := range split(*envs) {
		c.Envs = append(c.Envs, rbac.Env(e))
	}
	tok, err := v.Issue(c, *ttl)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	// Prove the token is acceptable before handing it out (catches a bad kind).
	if _, err := v.Verify(tok); err != nil {
		fmt.Fprintln(stderr, "refusing to print a token the server would reject: check -kind")
		return 1
	}
	fmt.Fprintln(stderr, "dev-only token: do not use outside local development")
	fmt.Fprint(stdout, tok)
	return 0
}

// issuer prefers an Ed25519 private key; otherwise falls back to the shared secret.
func issuer(getenv func(string) string) (*auth.Verifier, error) {
	if k := getenv("INFRAPILOT_PRIVATE_KEY"); k != "" {
		if getenv("INFRAPILOT_SECRET") != "" {
			return nil, errors.New("set either INFRAPILOT_PRIVATE_KEY or INFRAPILOT_SECRET, not both")
		}
		raw, err := base64.StdEncoding.DecodeString(k)
		if err != nil {
			return nil, errors.New("INFRAPILOT_PRIVATE_KEY is not valid base64")
		}
		return auth.NewEdIssuer(raw, "infrapilot", "infrapilot-api")
	}
	v, err := auth.NewVerifier([]byte(getenv("INFRAPILOT_SECRET")), "infrapilot", "infrapilot-api")
	if err != nil {
		return nil, errors.New("set INFRAPILOT_PRIVATE_KEY (recommended) or INFRAPILOT_SECRET: " + err.Error())
	}
	return v, nil
}

func split(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
