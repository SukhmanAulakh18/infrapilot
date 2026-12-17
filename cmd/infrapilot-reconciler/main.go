// Command infrapilot-reconciler applies approved requests to Kafka,
// Elasticsearch and Redis. Run any number of replicas: only the one holding
// the Redis leader lock reconciles, and every write carries its fencing token.
//
//	DATABASE_URL         Postgres DSN (required): source of approved requests
//	REDIS_ADDR           Redis for the leader lock, fencing and Redis namespaces (required)
//	REDIS_PASSWORD       optional
//	KAFKA_BROKERS        comma-separated brokers; Kafka requests dead-letter if unset
//	ES_URL, ES_API_KEY   Elasticsearch base URL / API key; ES requests dead-letter if unset
//	LIMITS_FILE          JSON of tier caps, quotas, capacity, prices (same file as the API)
//	RECONCILE_INTERVAL   default 15s
//	FULL_SWEEP_EVERY     default 20: every Nth pass checks that each resource still exists and has not drifted (the other passes only create new ones)
//	INSTANCE_ID          default hostname-pid
//	HEALTH_ADDR          default 0.0.0.0:8081; GET /healthz is 200 while the loop makes progress
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/SukhmanAulakh18/infrapilot/internal/backends"
	"github.com/SukhmanAulakh18/infrapilot/internal/esstore"
	"github.com/SukhmanAulakh18/infrapilot/internal/k8sstore"
	"github.com/SukhmanAulakh18/infrapilot/internal/kafkastore"
	"github.com/SukhmanAulakh18/infrapilot/internal/limits"
	"github.com/SukhmanAulakh18/infrapilot/internal/lock"
	"github.com/SukhmanAulakh18/infrapilot/internal/metrics"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
	"github.com/SukhmanAulakh18/infrapilot/internal/redisstore"
	"github.com/SukhmanAulakh18/infrapilot/internal/runner"
	"github.com/SukhmanAulakh18/infrapilot/internal/service"
)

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

	dsn, raddr := os.Getenv("DATABASE_URL"), os.Getenv("REDIS_ADDR")
	if dsn == "" || raddr == "" {
		return errors.New("DATABASE_URL and REDIS_ADDR are required")
	}
	st, err := service.NewPGStore(ctx, dsn)
	if err != nil {
		return fmt.Errorf("postgres: %w", err)
	}
	svc := service.NewWithStore(st, time.Hour)
	// Same file as the API: the reconciler re-checks policy before applying, so
	// it must judge a request against the same tiers the API approved it under.
	if path := os.Getenv("LIMITS_FILE"); path != "" {
		lc, err := limits.Load(path)
		if err != nil {
			return err
		}
		svc.WithLimits(lc)
		log.Info("limits loaded", "file", path, "tiers", len(lc.Tiers))
		if lc.Illustrative {
			log.Warn("limits", "warning", "the limits file is marked illustrative: these are example numbers, not measurements of your clusters (docs/LIMITS.md)")
		}
		for _, w := range lc.Warnings() {
			log.Warn("limits", "warning", w)
		}
	} else {
		log.Warn("limits", "note", "LIMITS_FILE not set: re-checking policy against built-in illustrative tiers")
	}

	rc := redis.NewClient(&redis.Options{Addr: raddr, Password: os.Getenv("REDIS_PASSWORD")})
	if err := rc.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("redis: %w", err)
	}

	router := backends.Router{Redis: redisstore.New(rc)}
	if b := os.Getenv("KAFKA_BROKERS"); b != "" {
		cl, err := kgo.NewClient(kgo.SeedBrokers(strings.Split(b, ",")...))
		if err != nil {
			return fmt.Errorf("kafka: %w", err)
		}
		defer cl.Close()
		router.Kafka = &kafkastore.Backend{Adm: kafkastore.FranzAdmin{C: kadm.NewClient(cl)}, Fence: redisstore.Fence{C: rc, Name: "kafka"}}
		log.Info("backend enabled", "type", "kafka")
	}
	if u := os.Getenv("ES_URL"); u != "" {
		router.ES = esstore.New(u, os.Getenv("ES_API_KEY"), redisstore.Fence{C: rc, Name: "es"})
		log.Info("backend enabled", "type", "elasticsearch")
	}

	kb, err := k8sstore.FromEnv(os.Getenv, redisstore.Fence{C: rc, Name: "k8s"})
	if err != nil {
		return fmt.Errorf("kubernetes: %w", err)
	}
	if kb != nil { // not assigned unless set: a nil *Backend in the interface would look configured
		router.Kubernetes = kb
		log.Info("backend enabled", "type", "kubernetes", "api", kb.BaseURL)
	}

	fullEvery := 20 // 5 minutes at the default interval
	if v := os.Getenv("FULL_SWEEP_EVERY"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 {
			fullEvery = n
		}
	}

	id := os.Getenv("INSTANCE_ID")
	if id == "" {
		h, _ := os.Hostname()
		id = fmt.Sprintf("%s-%d", h, os.Getpid())
	}
	interval := 15 * time.Second
	if v := os.Getenv("RECONCILE_INTERVAL"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			interval = d
		}
	}
	// The lease must outlive several intervals so one slow pass does not hand
	// leadership away, yet be short enough for fast failover.
	l := lock.Lock{C: rc, Name: "reconciler", Owner: id, TTL: 4 * interval}

	// Unhealthy if no iteration completes for several intervals plus headroom for
	// slow backend calls: a hung Kafka or Elasticsearch call gets the pod restarted.
	hb := &runner.Heartbeat{}
	reg := metrics.New()
	reg.Seed("infrapilot_reconciler_passes_total", "infrapilot_reconciler_pass_errors_total", "infrapilot_reconciler_applied_total",
		"infrapilot_reconciler_repaired_total", "infrapilot_reconciler_dead_letters_total", "infrapilot_reconciler_fenced_total")
	reg.SetGauge("infrapilot_reconciler_leader", 0)
	reg.SetGauge("infrapilot_reconciler_failed_requests", 0)
	reg.SetGauge("infrapilot_reconciler_unmanaged_requests", 0)
	obs := &runner.Observer{
		Role: func(l bool) {
			v := 0.0
			if l {
				v = 1
			}
			reg.SetGauge("infrapilot_reconciler_leader", v)
			if !l { // a standby has nothing failing; do not leave the last leader's value behind
				reg.SetGauge("infrapilot_reconciler_failed_requests", 0)
			}
		},
		Pass: func(r reconciler.Result, err error) { recordPass(reg, r, err) },
	}
	hmux := http.NewServeMux()
	hmux.Handle("/healthz", hb.Handler(4*interval+time.Minute))
	hmux.Handle("GET /metrics", reg.Handler())
	hsrv := &http.Server{Addr: envOr("HEALTH_ADDR", "0.0.0.0:8081"), Handler: hmux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := hsrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("health server", "err", err)
		}
	}()
	defer hsrv.Close()

	log.Info("starting", "instance", id, "interval", interval.String())
	runner.RunWithHeartbeat(ctx, l, func(token uint64) *reconciler.Reconciler {
		r := reconciler.New(svc.ApprovedSource(), router, token, 5)
		r.Repairs = svc.RepairSource()
		r.Retires = svc.RetireSource()
		r.View = svc.ViewSource()
		r.Access = svc.AccessSource()
		r.Tiers = svc.Limits().PolicyTiers()
		r.FullEvery = fullEvery
		return r
	}, interval, log, hb, obs)
	return nil
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

// recordPass turns one pass result into metrics.
func recordPass(reg *metrics.Registry, r reconciler.Result, err error) {
	reg.Add("infrapilot_reconciler_passes_total", 1)
	if err != nil {
		reg.Add("infrapilot_reconciler_pass_errors_total", 1)
	}
	// Requests the pass could not check, apply or repair (a backend is unreachable):
	// the pass itself still completes, so this is the only signal of it.
	reg.SetGauge("infrapilot_reconciler_failed_requests", float64(len(r.Failed)))
	reg.Add("infrapilot_reconciler_applied_total", uint64(len(r.Applied)))
	reg.Add("infrapilot_reconciler_repaired_total", uint64(len(r.Repaired)))
	reg.Add("infrapilot_reconciler_retired_total", uint64(len(r.Retired)))
	reg.Add("infrapilot_reconciler_dead_letters_total", uint64(len(r.Dead)))
	if r.Fenced {
		reg.Add("infrapilot_reconciler_fenced_total", 1)
	}
	// State, not events: how many approved resources differ from their approval right now.
	// Only a full pass sees every resource; the gauge keeps its value between them.
	if r.Full {
		reg.SetGauge("infrapilot_reconciler_drifted_requests", float64(len(r.Drifted)))
		reg.SetGauge("infrapilot_reconciler_unmanaged_requests", float64(len(r.Unmanaged)))
	}
	reg.SetGauge("infrapilot_reconciler_last_pass_timestamp_seconds", float64(time.Now().Unix()))
}
