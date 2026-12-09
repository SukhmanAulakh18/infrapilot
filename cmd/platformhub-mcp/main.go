// Command platformhub-mcp serves the MCP tools over stdio for ONE identity,
// taken from a signed token in PLATFORMHUB_TOKEN. Demo wiring: it uses an
// in-memory service and the dev secret from PLATFORMHUB_SECRET (>= 32 bytes).
// Phase 2b replaces the in-memory service with Postgres.
package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/SukhmanAulakh18/platformhub/internal/auth"
	"github.com/SukhmanAulakh18/platformhub/internal/mcpserver"
	"github.com/SukhmanAulakh18/platformhub/internal/service"
)

func main() {
	v, err := auth.NewVerifier([]byte(os.Getenv("PLATFORMHUB_SECRET")), "platformhub", "platformhub-api")
	if err != nil {
		fmt.Fprintln(os.Stderr, "PLATFORMHUB_SECRET:", err)
		os.Exit(1)
	}
	p, err := v.Verify(os.Getenv("PLATFORMHUB_TOKEN"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "PLATFORMHUB_TOKEN rejected")
		os.Exit(1)
	}
	svc := service.New(map[string]string{"acme": "B", "globex": "B"}, time.Hour)
	if err := mcpserver.New(svc, p).Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		fmt.Fprintln(os.Stderr, "server stopped:", err)
		os.Exit(1)
	}
}
