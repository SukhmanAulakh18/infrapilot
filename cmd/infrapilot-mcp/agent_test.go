package main

import (
	"errors"
	"testing"

	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
)

// A token that says "human" and holds an approver role must still not approve
// anything through the agent surface.
func TestMCPServerNeverActsAsAHuman(t *testing.T) {
	human := rbac.Principal{Subject: "pat", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.PlatformApprover}, Envs: rbac.AllEnvs}
	if err := rbac.CanApprove(human, "dana", "acme", rbac.EnvDev); err != nil {
		t.Fatalf("setup: the human should be able to approve: %v", err)
	}
	if err := rbac.CanApprove(asAgent(human), "dana", "acme", rbac.EnvDev); !errors.Is(err, rbac.ErrDenied) {
		t.Fatalf("through the MCP server the same token must be denied, got %v", err)
	}
}
