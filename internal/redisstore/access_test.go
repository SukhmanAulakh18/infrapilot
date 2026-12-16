package redisstore

import (
	"strings"
	"testing"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

const h = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func ns(name string, cmds ...string) reconciler.Desired {
	return reconciler.Desired{ID: "req-0001", Spec: policy.Request{Type: policy.Redis, Tenant: "acme", Name: name, Commands: cmds}}
}

func TestTheUserCanTouchOnlyTheApprovedPrefixWithApprovedCommandsAndNothingDangerous(t *testing.T) {
	got, err := aclRules(ns("acme:sessions"), h)
	if err != nil {
		t.Fatal(err)
	}
	want := "reset on #" + h + " ~acme:sessions* +@read +@write +ping -@dangerous"
	if strings.Join(got, " ") != want {
		t.Fatalf("\n got %v\nwant %s", got, want)
	}
	got, _ = aclRules(ns("acme:cache*", "+get", "set"), h)
	if strings.Join(got, " ") != "reset on #"+h+" ~acme:cache* +get +set -@dangerous" {
		t.Fatalf("a trailing star is not doubled, and a bare command is a grant: %v", got)
	}
}

func TestNothingFromARequestCanAddARuleOfItsOwn(t *testing.T) {
	for name, d := range map[string]reconciler.Desired{
		"a second key pattern":   ns("acme:x ~*"),
		"another team's prefix":  ns("globex:x"),
		"a tab":                  ns("acme:x\t+@all"),
		"a command with a space": ns("acme:x", "+get ~*"),
		"every key":              ns("acme:x", "allkeys"),
		"a channel rule":         ns("acme:x", "+get&*"),
		"a password rule":        ns("acme:x", ">hunter2"),
		"nopass":                 ns("acme:x", "+nopass"),
	} {
		if r, err := aclRules(d, h); err == nil {
			t.Errorf("%s was accepted: %v", name, r)
		}
	}
	for _, bad := range []string{"", "abc", strings.ToUpper(h), h + "0", "g" + h[1:]} {
		if _, err := aclRules(ns("acme:x"), bad); err == nil {
			t.Errorf("hash %q was accepted", bad)
		}
	}
}
