package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
	"github.com/SukhmanAulakh18/infrapilot/internal/revoke"
)

var root = rbac.Principal{Subject: "root", Kind: rbac.KindHuman, Envs: rbac.AllEnvs, Roles: []rbac.Role{rbac.Admin}}

func TestOnlyAHumanAdminMayRevoke(t *testing.T) {
	s := New(map[string]string{"acme": "B"}, time.Hour)
	aud := rbac.Principal{Subject: "ada", Kind: rbac.KindHuman, Envs: rbac.AllEnvs, Roles: []rbac.Role{rbac.Auditor}}
	agentAdmin := rbac.Principal{Subject: "bot", Kind: rbac.KindAgent, Envs: rbac.AllEnvs, Roles: []rbac.Role{rbac.Admin}}
	svcAdmin := rbac.Principal{Subject: "svc", Kind: rbac.KindService, Envs: rbac.AllEnvs, Roles: []rbac.Role{rbac.Admin}}
	for name, p := range map[string]rbac.Principal{"developer": dev, "tenant admin": tadm, "approver": pa1, "auditor": aud, "agent with admin role": agentAdmin, "service with admin role": svcAdmin} {
		if _, err := s.Revoke(bg, p, RevokeInput{JTI: "abc"}); !errors.Is(err, ErrDenied) {
			t.Errorf("%s revoked a token: %v", name, err)
		}
	}
	if es, _ := s.store.ListRevocations(bg); len(es) != 0 {
		t.Fatalf("a denied attempt left a revocation: %v", es)
	}
	if _, err := s.Revoke(bg, root, RevokeInput{JTI: "abc"}); err != nil {
		t.Fatal(err)
	}
}

func TestRevokeInputValidation(t *testing.T) {
	s := New(map[string]string{"acme": "B"}, time.Hour)
	for name, in := range map[string]RevokeInput{
		"neither":  {},
		"both":     {JTI: "a", Subject: "b"},
		"too long": {JTI: string(make([]byte, 65))},
	} {
		if _, err := s.Revoke(bg, root, in); !errors.Is(err, ErrConflict) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRevokeIsAuditedAtomicallyAndExpires(t *testing.T) {
	s := New(map[string]string{"acme": "B"}, time.Hour)
	e, err := s.Revoke(bg, root, RevokeInput{Subject: "dana", Reason: "laptop stolen"})
	if err != nil {
		t.Fatal(err)
	}
	if e.Kind != revoke.KindSubject || e.Key != "dana" || e.Cutoff.IsZero() || !e.Expires.After(e.At.Add(23*time.Hour)) {
		t.Fatalf("%+v", e)
	}
	es, _ := s.store.ListAuditAfter(bg, 0, 0)
	last := es[len(es)-1]
	if last.Action != "token.revoke" || last.Actor != "root" || last.Outcome != "allow" || last.Detail != "laptop stolen" {
		t.Fatalf("%+v", last)
	}
	// a rejected audit entry rolls the revocation back (it must not exist unrecorded)
	m := NewMemStore(nil)
	bad := AuditEntry{TS: time.Now(), Actor: "x", Action: "token.revoke", Target: "t", Outcome: "bogus"}
	if err := m.AddRevocation(bg, revoke.Entry{Kind: revoke.KindJTI, Key: "k", Expires: time.Now().Add(time.Hour)}, bad); !errors.Is(err, ErrAuditWrite) {
		t.Fatalf("%v", err)
	}
	if rs, _ := m.ListRevocations(bg); len(rs) != 0 {
		t.Fatal("revocation persisted without its audit entry")
	}
}

func TestRevokeTakesEffectOnThisReplicaImmediately(t *testing.T) {
	st := NewMemStore(map[string]string{"acme": "B"})
	s := NewWithStore(st, time.Hour)
	c := revoke.NewCache(s.RevocationLoader())
	_ = c.Refresh(bg)
	s.WithRevocationCache(c)
	if c.Revoked("tok", "dana", time.Now()) {
		t.Fatal("premise")
	}
	if _, err := s.Revoke(bg, root, RevokeInput{JTI: "tok"}); err != nil {
		t.Fatal(err)
	}
	if !c.Revoked("tok", "dana", time.Now()) {
		t.Fatal("revocation not enforced on the replica that handled it")
	}
	// another replica sharing the store sees it only once it refreshes
	other := revoke.NewCache(NewWithStore(st, time.Hour).RevocationLoader())
	if other.Revoked("tok", "dana", time.Now()) {
		t.Fatal("premise: not refreshed yet")
	}
	_ = other.Refresh(context.Background())
	if !other.Revoked("tok", "dana", time.Now()) {
		t.Fatal("a second replica did not pick the revocation up")
	}
}
