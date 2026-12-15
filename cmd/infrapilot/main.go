// Command infrapilot runs the REST API.
//
// Configuration (environment only; nothing secret is ever a flag):
//
//	CONSOLE                set to "off" to stop serving the web console at /console/
//	LIMITS_FILE            JSON of tier caps, per-tenant quotas, weights, cluster capacity, watermark, prices (see docs/LIMITS.md); unset = illustrative defaults
//	INFRAPILOT_JWKS        path or URL of a JWKS of Ed25519 keys; re-read every INFRAPILOT_JWKS_REFRESH (default 1m, min 10s)
//	INFRAPILOT_PUBLIC_KEY  base64 Ed25519 public key: EdDSA tokens, server cannot mint (recommended)
//	INFRAPILOT_SECRET      HS256 shared secret, at least 32 bytes (dev); set exactly one of the three
//	DEMO_MODE=1         a token-free sandbox: throwaway keys, sample data, sign in as made-up people (refuses to start next to a real DATABASE_URL, REDIS_ADDR or key)
//	DEMO_MAX_AGE        with DEMO_MODE: exit cleanly after this long (e.g. 6h) so a restart policy hands out a fresh sandbox
//	DATABASE_URL        Postgres DSN; if unset, an in-memory store is used (dev only)
//	REDIS_ADDR          shared rate limiter across replicas; if unset, per-process (optional)
//	LISTEN_ADDR         API listen address (default 127.0.0.1:8080)
//	METRICS_ADDR        /metrics listen address (default 127.0.0.1:9090); kept on a
//	                    separate port so it is never exposed through the API ingress
package main

import (
	"context"
	"errors"
	"github.com/SukhmanAulakh18/infrapilot/internal/assistant"
	"github.com/redis/go-redis/v9"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/auth"
	"github.com/SukhmanAulakh18/infrapilot/internal/console"
	"github.com/SukhmanAulakh18/infrapilot/internal/demo"
	"github.com/SukhmanAulakh18/infrapilot/internal/httpapi"
	"github.com/SukhmanAulakh18/infrapilot/internal/limits"
	"github.com/SukhmanAulakh18/infrapilot/internal/metrics"
	"github.com/SukhmanAulakh18/infrapilot/internal/ratelimit"
	"github.com/SukhmanAulakh18/infrapilot/internal/redisstore"
	"github.com/SukhmanAulakh18/infrapilot/internal/revoke"
	"github.com/SukhmanAulakh18/infrapilot/internal/service"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// verifyLoop re-verifies the audit hash chain periodically and exports the
// result, so a tampered history raises an alert instead of waiting for a human
// to ask. The verifier is an internal read-only auditor identity.
func verifyLoop(ctx context.Context, svc *service.Service, reg *metrics.Registry, log *slog.Logger, anchorPath string) {
	af := service.AnchorFile{Path: anchorPath}
	w := svc.NewAuditWatcher()
	tick := time.NewTicker(5 * time.Minute)
	defer tick.Stop()
	// Every check reads the entries added since the last; every 12th (hourly)
	// re-reads the whole log, which is what finds an edit to an old entry.
	for n := 0; ; n++ {
		verifyOnce(ctx, w, af, anchorPath != "", n%12 == 0, reg, log)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// verifyOnce walks the chain, checks it against previously recorded anchors
// (when configured) and records a new anchor if the chain grew.
func verifyOnce(ctx context.Context, w *service.AuditWatcher, af service.AnchorFile, anchored, full bool, reg *metrics.Registry, log *slog.Logger) {
	var anchors []service.Anchor
	var err error
	if anchored {
		if anchors, err = af.Load(); err != nil {
			log.Error("cannot read audit anchors", "err", err)
			return
		}
	}
	res, err := w.Check(ctx, anchors, full)
	if err != nil {
		log.Error("audit verify failed to run", "err", err)
		return
	}
	if !res.OK {
		reg.SetGauge("infrapilot_audit_chain_ok", 0)
		log.Error("AUDIT CHAIN BROKEN", "first_bad_index", res.FirstBad, "reason", res.Reason)
		return
	}
	reg.SetGauge("infrapilot_audit_chain_ok", 1)
	reg.SetGauge("infrapilot_audit_entries", float64(res.Count))
	if anchored && res.Count > 0 && (len(anchors) == 0 || anchors[len(anchors)-1].Count < res.Count) {
		if err := af.Append(service.Anchor{Count: res.Count, Head: res.Head, At: time.Now().UTC()}); err != nil {
			log.Error("cannot record audit anchor", "err", err)
		}
	}
}

// opsLoop exports queue and pool health as gauges every 15 seconds, so an
// alert can fire on a stuck approval queue or a nearly full pool.
func opsLoop(ctx context.Context, svc *service.Service, reg *metrics.Registry, log *slog.Logger) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		publishOps(ctx, svc, reg, log)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// publishOps sets the gauges from one snapshot. When the snapshot fails the old
// values would keep looking healthy, so infrapilot_ops_snapshot_ok drops to 0
// and an alert watches it.
func publishOps(ctx context.Context, svc *service.Service, reg *metrics.Registry, log *slog.Logger) {
	o, err := svc.OpsSnapshot(ctx)
	if err != nil {
		log.Warn("ops snapshot failed", "err", err)
		reg.SetGauge("infrapilot_ops_snapshot_ok", 0)
		return
	}
	reg.SetGauge("infrapilot_ops_snapshot_ok", 1)
	reg.SetGauge("infrapilot_requests_pending", float64(o.Pending))
	reg.SetGauge("infrapilot_requests_approved_open", float64(o.Approved))
	reg.SetGauge("infrapilot_oldest_pending_seconds", o.OldestPendingSeconds)
	for _, p := range o.Pools {
		reg.SetGauge("infrapilot_pool_"+p.Resource+"_utilization_ratio", p.Pct/100)
	}
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	sandbox := demo.Enabled(os.Getenv)
	var v *auth.Verifier
	var err error
	if sandbox {
		if err = demo.Guard(os.Getenv); err != nil {
			return err
		}
		v, err = demo.NewIssuer("infrapilot", "infrapilot-api")
	} else {
		v, err = auth.FromEnv(os.Getenv, "infrapilot", "infrapilot-api")
	}
	if err != nil {
		return errors.New("auth: " + err.Error())
	}
	if sandbox { // optional: exit cleanly after this long so a restart policy gives the next visitor a fresh sandbox
		if d, e := time.ParseDuration(os.Getenv("DEMO_MAX_AGE")); e == nil && d >= time.Minute {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, d)
			defer cancel()
		}
	}
	src := os.Getenv("INFRAPILOT_JWKS")
	if src == "" {
		src = os.Getenv("INFRAPILOT_OIDC_JWKS")
	}
	if src != "" { // key rotation: re-read the key set
		every := 1 * time.Minute
		if d, err := time.ParseDuration(os.Getenv("INFRAPILOT_JWKS_REFRESH")); err == nil && d >= 10*time.Second {
			every = d
		}
		go auth.WatchJWKS(ctx, v, src, every, log)
	}

	window, err := service.ApprovalWindowFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	var svc *service.Service
	if dsn := os.Getenv("DATABASE_URL"); dsn != "" {
		st, err := service.NewPGStore(ctx, dsn)
		if err != nil {
			return errors.New("postgres: " + err.Error())
		}
		svc = service.NewWithStore(st, window)
		log.Info("store", "kind", "postgres")
	} else {
		svc = service.New(map[string]string{"acme": "B", "globex": "B"}, window)
		log.Warn("store", "kind", "memory", "note", "state is lost on restart; set DATABASE_URL")
	}

	if sandbox {
		lc, err := demo.Limits()
		if err != nil {
			return err
		}
		svc.WithLimits(lc)
		if err := demo.Seed(ctx, svc); err != nil {
			return errors.New("demo seed: " + err.Error())
		}
		log.Warn("DEMO MODE", "note", "a sandbox: throwaway keys, sample data, anyone can sign in as a made-up person; nothing reaches Kafka, Elasticsearch or Redis")
	}
	if path := os.Getenv("LIMITS_FILE"); path != "" && !sandbox {
		lc, err := limits.Load(path)
		if err != nil {
			return err // a limits file we cannot trust must not fall back to defaults
		}
		svc.WithLimits(lc)
		log.Info("limits loaded", "file", path, "tiers", len(lc.Tiers))
		if lc.Illustrative {
			log.Warn("limits", "warning", "the limits file is marked illustrative: these are example numbers, not measurements of your clusters (docs/LIMITS.md)")
		}
		for _, w := range lc.Warnings() {
			log.Warn("limits", "warning", w)
		}
	} else if !sandbox {
		log.Warn("limits", "note", "LIMITS_FILE not set: using built-in illustrative tiers, no cluster capacity checks, illustrative prices")
	}

	reg := metrics.New()
	var rl ratelimit.Limiter = ratelimit.NewMemory(10, 20)
	if addr := os.Getenv("REDIS_ADDR"); addr != "" {
		rc := redis.NewClient(&redis.Options{Addr: addr, Password: os.Getenv("REDIS_PASSWORD")})
		rl = ratelimit.NewRedis(redisstore.Evaler{C: rc}, 10, 20) // shared across replicas
		log.Info("rate limiter", "kind", "redis", "addr", addr)
	}
	// Revocations: loaded before serving (a list we cannot read must not be
	// treated as empty), then refreshed so a revocation made on another replica
	// arrives within one interval.
	revs := revoke.NewCache(svc.RevocationLoader())
	if err := revs.Refresh(ctx); err != nil {
		return errors.New("load revocation list: " + err.Error())
	}
	svc.WithRevocationCache(revs)
	reg.SetGauge("infrapilot_revocation_refresh_ok", 1)
	every := 10 * time.Second
	if d, err := time.ParseDuration(os.Getenv("REVOCATION_REFRESH")); err == nil && d >= time.Second {
		every = d
	}
	go revs.Watch(ctx, every, log, func(ok bool) {
		if ok {
			reg.SetGauge("infrapilot_revocation_refresh_ok", 1)
		} else {
			reg.SetGauge("infrapilot_revocation_refresh_ok", 0)
		}
	})
	root := http.NewServeMux()
	asst := assistant.FromEnv(svc, os.Getenv)
	if asst != nil {
		reg.Seed("infrapilot_assistant_model_calls_total", "infrapilot_assistant_refused_total") // visible at 0 before the first use
		asst.OnCall = func() { reg.Add("infrapilot_assistant_model_calls_total", 1) }
		asst.OnRefused = func() { reg.Add("infrapilot_assistant_refused_total", 1) }
		log.Info("assistant enabled", "model", asst.UsedModel(), "sends_to", asst.Host(), "note", "questions and request text go to that host")
	}
	root.Handle("/", httpapi.NewFull(svc, v, rl, revs, asst))
	if sandbox {
		root.Handle("/demo/", demo.Handler(v))
	}
	if os.Getenv("CONSOLE") != "off" {
		root.Handle("/console/", console.Handler())
		log.Info("web console enabled", "path", "/console/")
	}
	api := httpapi.AccessLog(log, reg.Middleware(root))

	apiSrv := &http.Server{Addr: env("LISTEN_ADDR", "127.0.0.1:8080"), Handler: api,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second}
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", reg.Handler())
	metSrv := &http.Server{Addr: env("METRICS_ADDR", "127.0.0.1:9090"), Handler: mux, ReadHeaderTimeout: 5 * time.Second}

	go opsLoop(ctx, svc, reg, log)
	go verifyLoop(ctx, svc, reg, log, os.Getenv("AUDIT_ANCHOR_FILE"))

	errc := make(chan error, 2)
	for _, s := range []*http.Server{apiSrv, metSrv} {
		go func() {
			log.Info("listening", "addr", s.Addr)
			errc <- s.ListenAndServe()
		}()
	}
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = metSrv.Shutdown(sctx)
	return apiSrv.Shutdown(sctx)
}
