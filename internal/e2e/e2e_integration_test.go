//go:build integration

// Package e2e exercises the whole chain on real services: a request is
// submitted and approved through the service on Postgres, then competing
// reconcilers (leader lock + fencing in real Redis) create the namespace.
package e2e

import (
	"context"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/SukhmanAulakh18/infrapilot/internal/backends"
	"github.com/SukhmanAulakh18/infrapilot/internal/lock"
	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
	"github.com/SukhmanAulakh18/infrapilot/internal/redisstore"
	"github.com/SukhmanAulakh18/infrapilot/internal/runner"
	"github.com/SukhmanAulakh18/infrapilot/internal/service"
)

func TestSubmitApproveThenLeaderReconcilesIntoRedis(t *testing.T) {
	dsn, raddr := os.Getenv("INFRAPILOT_TEST_PG_DSN"), os.Getenv("INFRAPILOT_TEST_REDIS_ADDR")
	if dsn == "" || raddr == "" {
		t.Skip("needs both services; run scripts/e2e-test.sh")
	}
	ctx := context.Background()
	st, err := service.NewPGStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.UpsertTenant(ctx, "acme", "B"); err != nil {
		t.Fatal(err)
	}
	svc := service.NewWithStore(st, time.Hour)
	rc := redis.NewClient(&redis.Options{Addr: raddr})
	defer rc.Close()
	rc.FlushAll(ctx)

	dev := rbac.Principal{Subject: "dana", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.TenantDeveloper}, TenantID: "acme", Envs: rbac.AllEnvs}
	pat := rbac.Principal{Subject: "pat", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.PlatformApprover}, Envs: rbac.AllEnvs}
	r, err := svc.Submit(ctx, dev, policy.Request{Type: policy.Redis, Tenant: "acme", Env: policy.Dev, Name: "acme:sessions",
		MaxMemoryGB: 2, EvictionPolicy: "allkeys-lru"})
	if err != nil {
		t.Fatal(err)
	}

	// Only this request, so other tests' approved requests in the same database do not matter.
	src := only{svc.ApprovedSource(), map[string]bool{r.ID: true}}
	// Not approved yet: a reconciler must create nothing.
	res, _ := reconciler.New(src, backends.Router{Redis: redisstore.New(rc)}, 1, 3).Pass(ctx)
	if len(res.Applied) != 0 {
		t.Fatalf("applied an unapproved request: %+v", res)
	}
	if _, err := svc.Approve(ctx, pat, r.ID); err != nil {
		t.Fatal(err)
	}

	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	start := func(owner string) (stop func()) {
		cctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		l := lock.Lock{C: rc, Name: "reconciler", Owner: owner, TTL: 300 * time.Millisecond}
		go func() {
			defer close(done)
			runner.Run(cctx, l, func(tok uint64) *reconciler.Reconciler {
				return reconciler.New(src, backends.Router{Redis: redisstore.New(rc)}, tok, 3)
			}, 50*time.Millisecond, quiet)
		}()
		return func() { cancel(); <-done }
	}

	stopA := start("replica-a")
	stopB := start("replica-b") // competes; must not double-apply
	waitFor(t, func() bool { n, _ := rc.Exists(ctx, "ph:ns:acme:acme:sessions").Result(); return n == 1 })

	h, _ := rc.HGetAll(ctx, "ph:ns:acme:acme:sessions").Result()
	if h["request_id"] != r.ID || h["max_memory_gb"] != "2" || h["eviction"] != "allkeys-lru" {
		t.Fatalf("namespace: %v", h)
	}
	leaderTok, _ := rc.HGet(ctx, "ph:lock:reconciler", "token").Result()
	owner, _ := rc.HGet(ctx, "ph:lock:reconciler", "owner").Result()
	if leaderTok != "1" {
		t.Fatalf("first leader token %q", leaderTok)
	}

	// Kill the leader: the other replica takes over with a HIGHER token.
	if owner == "replica-a" {
		stopA()
		defer stopB()
	} else {
		stopB()
		defer stopA()
	}
	waitFor(t, func() bool { v, _ := rc.HGet(ctx, "ph:lock:reconciler", "token").Result(); return v == "2" })
	if n, _ := rc.Exists(ctx, "ph:ns:acme:acme:sessions").Result(); n != 1 {
		t.Fatal("namespace lost during failover")
	}
	if f, _ := rc.Get(ctx, "ph:fence:redis").Result(); f != "1" && f != "2" {
		t.Errorf("fence %q", f)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("condition not reached in time")
}
