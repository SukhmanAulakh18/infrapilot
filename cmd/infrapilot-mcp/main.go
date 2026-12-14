// Command infrapilot-mcp serves the MCP tools over stdio for ONE identity,
// taken from a signed token in INFRAPILOT_TOKEN, so an AI agent works against
// the same platform state as everyone else.
//
//	DATABASE_URL         Postgres DSN, the same database as the API. If unset the
//	                     server runs on an empty in-memory demo and says so on stderr.
//	LIMITS_FILE          JSON of tier caps, quotas and capacity (same file as the API)
//	INFRAPILOT_TOKEN     the agent's token (see infrapilot-token for development)
//	INFRAPILOT_PUBLIC_KEY / INFRAPILOT_SECRET / INFRAPILOT_JWKS  how the token is verified
//
// The token is checked again before every tool call: once it expires, or is
// revoked, every call fails. Standard output carries the protocol, so all
// logging goes to standard error.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/SukhmanAulakh18/infrapilot/internal/auth"
	"github.com/SukhmanAulakh18/infrapilot/internal/limits"
	"github.com/SukhmanAulakh18/infrapilot/internal/mcpserver"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
	"github.com/SukhmanAulakh18/infrapilot/internal/revoke"
	"github.com/SukhmanAulakh18/infrapilot/internal/service"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "infrapilot-mcp:", err)
		os.Exit(1)
	}
}

func run() error {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	v, err := auth.FromEnv(os.Getenv, "infrapilot", "infrapilot-api")
	if err != nil {
		return fmt.Errorf("auth: %w", err)
	}
	p, meta, err := v.VerifyMeta(os.Getenv("INFRAPILOT_TOKEN"))
	if err != nil {
		return fmt.Errorf("INFRAPILOT_TOKEN rejected")
	}
	// Whoever holds the token, this server is the agent surface: it never acts with
	// more than an agent may (read, propose, view capacity), so the rule that agents
	// propose and humans approve holds even for a token that claims to be a human.
	p = asAgent(p)

	window, err := service.ApprovalWindowFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	var svc *service.Service
	if dsn := os.Getenv("DATABASE_URL"); dsn != "" {
		st, err := service.NewPGStore(ctx, dsn)
		if err != nil {
			return fmt.Errorf("postgres: %w", err)
		}
		defer st.Close()
		svc = service.NewWithStore(st, window)
	} else {
		svc = service.New(map[string]string{"acme": "B", "globex": "B"}, window)
		log.Warn("no DATABASE_URL: this is an empty in-memory demo, not your platform")
	}
	if path := os.Getenv("LIMITS_FILE"); path != "" {
		lc, err := limits.Load(path)
		if err != nil {
			return err
		}
		svc.WithLimits(lc)
	}

	revs := revoke.NewCache(svc.RevocationLoader())
	if err := revs.Refresh(ctx); err != nil {
		return fmt.Errorf("load revocation list: %w", err)
	}
	go revs.Watch(ctx, 10*time.Second, log, func(bool) {})

	guard := mcpserver.TokenGuard(meta.Exp, func() bool { return revs.Revoked(meta.Jti, p.Subject, meta.Iat) })
	if err := mcpserver.New(svc, p, mcpserver.WithGuard(guard)).Run(ctx, &mcp.StdioTransport{}); err != nil {
		return fmt.Errorf("server stopped: %w", err)
	}
	return nil
}

// asAgent returns p limited to what an agent may do, whatever kind its token claims.
func asAgent(p rbac.Principal) rbac.Principal {
	p.Kind = rbac.KindAgent
	return p
}
