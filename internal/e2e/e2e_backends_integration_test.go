//go:build integration

package e2e

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/SukhmanAulakh18/infrapilot/internal/backends"
	"github.com/SukhmanAulakh18/infrapilot/internal/esstore"
	"github.com/SukhmanAulakh18/infrapilot/internal/kafkastore"
	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/rbac"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
	"github.com/SukhmanAulakh18/infrapilot/internal/redisstore"
	"github.com/SukhmanAulakh18/infrapilot/internal/service"
)

// The backend tests build their requests by hand, so nothing proved that a request
// policy ACCEPTS ends up as the right thing on a real platform (an Elasticsearch
// template once matched only names policy refuses). These go the whole way: policy,
// approval in Postgres, one reconciler pass, then the real Kafka or Elasticsearch.

// only hands the reconciler one request, so tests sharing a database cannot trip
// over each other's approved requests.
type only struct {
	src reconciler.Source
	ids map[string]bool
}

func (o only) Approved(ctx context.Context) ([]reconciler.Desired, error) {
	all, err := o.src.Approved(ctx)
	var out []reconciler.Desired
	for _, d := range all {
		if o.ids[d.ID] {
			out = append(out, d)
		}
	}
	return out, err
}

type world struct {
	ctx      context.Context
	svc      *service.Service
	rc       *redis.Client
	dev, pat rbac.Principal
}

func newWorld(t *testing.T) *world {
	t.Helper()
	dsn, raddr := os.Getenv("INFRAPILOT_TEST_PG_DSN"), os.Getenv("INFRAPILOT_TEST_REDIS_ADDR")
	if dsn == "" || raddr == "" {
		t.Skip("needs Postgres and Redis; run scripts/e2e-test.sh or the CI integration job")
	}
	ctx := context.Background()
	st, err := service.NewPGStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.UpsertTenant(ctx, "acme", "B"); err != nil {
		t.Fatal(err)
	}
	rc := redis.NewClient(&redis.Options{Addr: raddr})
	t.Cleanup(func() { rc.Close() })
	return &world{ctx: ctx, svc: service.NewWithStore(st, time.Hour), rc: rc,
		dev: rbac.Principal{Subject: "dana", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.TenantDeveloper}, TenantID: "acme", Envs: rbac.AllEnvs},
		pat: rbac.Principal{Subject: "pat", Kind: rbac.KindHuman, Roles: []rbac.Role{rbac.PlatformApprover}, Envs: rbac.AllEnvs}}
}

// approved submits through the real service and approves (dev needs one human).
func (w *world) approved(t *testing.T, sp policy.Request) string {
	t.Helper()
	r, err := w.svc.Submit(w.ctx, w.dev, sp)
	if err != nil {
		t.Fatalf("policy refused a spec this test believes valid: %v", err)
	}
	if _, err := w.svc.Approve(w.ctx, w.pat, r.ID); err != nil {
		t.Fatal(err)
	}
	return r.ID
}

// pass runs one reconciler pass for exactly these requests. The fencing token only
// has to grow, so the clock serves.
func (w *world) pass(t *testing.T, be backends.Router, ids ...string) reconciler.Result {
	t.Helper()
	set := map[string]bool{}
	for _, id := range ids {
		set[id] = true
	}
	res, err := reconciler.New(only{w.svc.ApprovedSource(), set}, be, uint64(time.Now().UnixNano()), 3).Pass(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Failed) > 0 || len(res.Dead) > 0 {
		t.Fatalf("pass failed: %+v", res)
	}
	return res
}

func TestApprovedKafkaTopicBecomesTheApprovedTopic(t *testing.T) {
	brokers := os.Getenv("INFRAPILOT_TEST_KAFKA_BROKERS")
	if brokers == "" {
		t.Skip("INFRAPILOT_TEST_KAFKA_BROKERS not set")
	}
	w := newWorld(t)
	cl, err := kgo.NewClient(kgo.SeedBrokers(strings.Split(brokers, ",")...))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cl.Close)
	adm := kadm.NewClient(cl)
	be := &kafkastore.Backend{Adm: kafkastore.FranzAdmin{C: adm}, Fence: redisstore.Fence{C: w.rc, Name: "kafka"}}

	name := "acme.e2e" + time.Now().Format("150405") + ".events"
	t.Cleanup(func() { _, _ = adm.DeleteTopics(context.Background(), name) })
	// dev, so a one-broker cluster can hold it; production's replication factor 3 is policy's job (its own tests).
	id := w.approved(t, policy.Request{Type: policy.Kafka, Tenant: "acme", Env: policy.Dev, Name: name,
		Partitions: 3, ReplicationFactor: 1, MinISR: 1, RetentionDays: 3, CleanupPolicy: "delete"})

	if res := w.pass(t, backends.Router{Kafka: be}, id); len(res.Applied) != 1 {
		t.Fatalf("one request should have been applied: %+v", res)
	}
	st, err := kafkastore.FranzAdmin{C: adm}.TopicState(w.ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if st.Partitions != 3 || st.RF != 1 || st.Configs["min.insync.replicas"] != "1" || st.Configs["retention.ms"] != "259200000" {
		t.Fatalf("the live topic is not the approved one: %+v", st)
	}
	if diffs, err := be.Drift(w.ctx, reconciler.Desired{ID: id, Spec: mustSpec(t, w, id)}); err != nil || len(diffs) != 0 {
		t.Fatalf("a freshly applied topic must not drift: %v %v", diffs, err)
	}
	// a second pass changes nothing
	if res := w.pass(t, backends.Router{Kafka: be}, id); len(res.Applied) != 0 {
		t.Fatalf("second pass applied again: %+v", res)
	}
}

func mustSpec(t *testing.T, w *world, id string) policy.Request {
	t.Helper()
	ds, err := w.svc.ApprovedSource().Approved(w.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range ds {
		if d.ID == id {
			return d.Spec
		}
	}
	t.Fatalf("request %s is not approved", id)
	return policy.Request{}
}

func esDo(t *testing.T, method, base, path, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, base+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestApprovedElasticsearchRequestCoversRolloverIndicesAndOverlappingNames(t *testing.T) {
	base := os.Getenv("INFRAPILOT_TEST_ES_URL")
	if base == "" {
		t.Skip("INFRAPILOT_TEST_ES_URL not set")
	}
	w := newWorld(t)
	be := esstore.New(base, "", redisstore.Fence{C: w.rc, Name: "es"})
	stamp := time.Now().Format("150405")
	short, long := "acme-e2e"+stamp, "acme-e2e"+stamp+"-eu"
	// policy requires a lifecycle policy name; make one so index creation is clean
	if code, body := esDo(t, "PUT", base, "/_ilm/policy/e2e-"+stamp, `{"policy":{"phases":{"hot":{"actions":{}}}}}`); code != 200 {
		t.Fatalf("ilm policy: %d %s", code, body)
	}
	t.Cleanup(func() {
		for _, n := range []string{short, long} {
			esDo(t, "DELETE", base, "/"+n+"-000001", "")
			esDo(t, "DELETE", base, "/_index_template/"+esstore.TemplateName(n), "")
		}
		esDo(t, "DELETE", base, "/_ilm/policy/e2e-"+stamp, "")
	})
	spec := func(name string) policy.Request {
		return policy.Request{Type: policy.ES, Tenant: "acme", Env: policy.Dev, Name: name, ShardSizeGB: 20, Replicas: 0,
			ILMPolicy: "e2e-" + stamp, ExpectedStorageGB: 100}
	}
	// two requests of one tenant whose patterns overlap: Elasticsearch refuses overlapping
	// templates of equal priority, so the second would fail after two humans approved it
	a, b := w.approved(t, spec(short)), w.approved(t, spec(long))
	if res := w.pass(t, backends.Router{ES: be}, a, b); len(res.Applied) != 2 {
		t.Fatalf("both requests should have been applied: %+v", res)
	}
	for _, idx := range []string{short + "-000001", long + "-000001"} { // what ILM rollover creates
		if code, body := esDo(t, "PUT", base, "/"+idx, ""); code != 200 {
			t.Fatalf("create %s: %d %s", idx, code, body)
		}
		_, body := esDo(t, "GET", base, "/"+idx+"/_settings", "")
		var doc map[string]struct {
			Settings struct {
				Index map[string]any `json:"index"`
			} `json:"settings"`
		}
		if err := json.Unmarshal([]byte(body), &doc); err != nil {
			t.Fatal(err)
		}
		got := doc[idx].Settings.Index
		if got["number_of_shards"] != "5" || got["number_of_replicas"] != "0" {
			t.Fatalf("%s did not get the approved settings (5 shards, 0 replicas): %s", idx, body)
		}
		if lc, _ := got["lifecycle"].(map[string]any); lc["name"] != "e2e-"+stamp {
			t.Fatalf("%s lacks the approved lifecycle policy: %s", idx, body)
		}
	}
	for _, id := range []string{a, b} {
		if diffs, err := be.Drift(w.ctx, reconciler.Desired{ID: id, Spec: mustSpec(t, w, id)}); err != nil || len(diffs) != 0 {
			t.Fatalf("a fresh template must not drift on a real cluster: %v %v", diffs, err)
		}
	}
}
