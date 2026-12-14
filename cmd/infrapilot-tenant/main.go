// Command infrapilot-tenant creates a tenant, or changes its tier, in Postgres.
// Without a tenant row every request for that tenant is refused as unknown.
//
//	DATABASE_URL=postgres://... infrapilot-tenant -id acme -tier B
//
// The ID is lowercase letters and digits only (see policy.ValidTenantID). With
// LIMITS_FILE set the tier must be one the file defines; otherwise one of the
// built-in illustrative tiers.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/limits"
	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/service"
)

type tenantStore interface {
	UpsertTenant(ctx context.Context, id, tier string) error
	Close()
}

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr, func(ctx context.Context, dsn string) (tenantStore, error) {
		return service.NewPGStore(ctx, dsn)
	}))
}

func run(args []string, getenv func(string) string, stdout, stderr io.Writer, open func(context.Context, string) (tenantStore, error)) int {
	fs := flag.NewFlagSet("infrapilot-tenant", flag.ContinueOnError)
	fs.SetOutput(stderr)
	id := fs.String("id", "", "tenant id: lowercase letters and digits, 1-32 characters")
	tier := fs.String("tier", "", "tier name, e.g. A, B or C")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fail := func(err error) int { fmt.Fprintln(stderr, "infrapilot-tenant:", err); return 1 }

	if err := policy.ValidTenantID(*id); err != nil {
		return fail(err) // before anything else, so a typo never needs a database to be reported
	}
	cfg := limits.Default()
	if path := getenv("LIMITS_FILE"); path != "" {
		c, err := limits.Load(path)
		if err != nil {
			return fail(err)
		}
		cfg = c
	}
	if _, ok := cfg.PolicyTiers()[*tier]; !ok {
		return fail(fmt.Errorf("tier %q is not defined in the limits", *tier))
	}
	dsn := getenv("DATABASE_URL")
	if dsn == "" {
		return fail(errors.New("DATABASE_URL is not set"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := open(ctx, dsn)
	if err != nil {
		return fail(err)
	}
	defer st.Close()
	if err := st.UpsertTenant(ctx, *id, *tier); err != nil {
		return fail(err)
	}
	fmt.Fprintf(stdout, "tenant %s is at tier %s\n", *id, *tier)
	return 0
}
