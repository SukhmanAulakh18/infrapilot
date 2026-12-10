// Command infrapilot-token mints a signed API token for LOCAL DEVELOPMENT and
// demos. It needs the same INFRAPILOT_SECRET as the server, so anyone who can
// run it can already forge any identity: never ship it or its secret to
// production, where tokens must come from an identity provider.
//
//	export INFRAPILOT_SECRET="$(openssl rand -hex 32)"
//	TOKEN=$(go run ./cmd/infrapilot-token -sub dana -kind human -roles tenant-developer -tenant acme)
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/auth"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

func main() { os.Exit(run(os.Args[1:], os.Getenv("INFRAPILOT_SECRET"), os.Stdout, os.Stderr)) }

func run(args []string, secret string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("infrapilot-token", flag.ContinueOnError)
	fs.SetOutput(stderr)
	sub := fs.String("sub", "", "subject (who the token is for), required")
	kind := fs.String("kind", "human", "human | agent | service")
	roles := fs.String("roles", "", "comma-separated roles, e.g. tenant-developer")
	tenant := fs.String("tenant", "", "tenant id (empty for platform-wide roles)")
	envs := fs.String("envs", "dev,prod", "comma-separated environments the token may use")
	ttl := fs.Duration("ttl", time.Hour, "lifetime; at most "+auth.MaxTTL.String())
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *sub == "" {
		fmt.Fprintln(stderr, "-sub is required")
		return 2
	}
	if *ttl <= 0 || *ttl > auth.MaxTTL {
		fmt.Fprintf(stderr, "-ttl must be between 1s and %s\n", auth.MaxTTL)
		return 2
	}
	v, err := auth.NewVerifier([]byte(secret), "infrapilot", "infrapilot-api")
	if err != nil {
		fmt.Fprintln(stderr, "INFRAPILOT_SECRET:", err)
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

func split(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
