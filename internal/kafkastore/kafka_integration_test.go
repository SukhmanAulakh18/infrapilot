//go:build integration

package kafkastore

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

func realBackend(t *testing.T) (*Backend, *kadm.Client) {
	brokers := os.Getenv("INFRAPILOT_TEST_KAFKA_BROKERS")
	if brokers == "" {
		t.Skip("INFRAPILOT_TEST_KAFKA_BROKERS not set")
	}
	cl, err := kgo.NewClient(kgo.SeedBrokers(strings.Split(brokers, ",")...))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cl.Close)
	adm := kadm.NewClient(cl)
	return &Backend{Adm: FranzAdmin{C: adm}, Fence: &fence{}}, adm
}

// A single-broker test cluster cannot hold replication factor 3, so the spec
// uses rf 1 / min.insync.replicas 1. The backend passes through whatever was
// approved; policy (not the backend) is what enforces prod's rf 3.
func TestRealBrokerCreatesTopicWithApprovedConfig(t *testing.T) {
	b, adm := realBackend(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	name := "acme.it" + time.Now().Format("150405") + ".events"
	sp := policy.Request{Type: policy.Kafka, Tenant: "acme", Name: name, Partitions: 6, ReplicationFactor: 1,
		MinISR: 1, RetentionDays: 3, CleanupPolicy: "delete"}
	d := reconciler.Desired{ID: "r1", Spec: sp}

	if has, err := b.Has(ctx, d); err != nil || has {
		t.Fatalf("before: has=%v err=%v", has, err)
	}
	for i := 0; i < 3; i++ { // idempotent: "already exists" is success
		if err := b.Apply(ctx, 1, d); err != nil {
			t.Fatalf("apply %d: %v", i, err)
		}
	}
	if has, err := b.Has(ctx, d); err != nil || !has {
		t.Fatalf("after: has=%v err=%v", has, err)
	}

	ds, err := adm.ListTopics(ctx, name)
	if err != nil || len(ds[name].Partitions) != 6 {
		t.Fatalf("partitions: %v %v", len(ds[name].Partitions), err)
	}
	rc, err := adm.DescribeTopicConfigs(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	cfg := map[string]string{}
	for _, c := range rc[0].Configs {
		if c.Value != nil {
			cfg[c.Key] = *c.Value
		}
	}
	if cfg["retention.ms"] != "259200000" || cfg["min.insync.replicas"] != "1" || cfg["cleanup.policy"] != "delete" {
		t.Fatalf("broker config: ret=%s isr=%s cleanup=%s", cfg["retention.ms"], cfg["min.insync.replicas"], cfg["cleanup.policy"])
	}

	// Drift on a real broker: clean right after apply, reported after an
	// out-of-band change, and never repaired by detection.
	if diffs, err := b.Drift(ctx, d); err != nil || len(diffs) != 0 {
		t.Fatalf("fresh topic drifted: %v %v", diffs, err)
	}
	changed := "1000"
	resp, err := adm.AlterTopicConfigs(ctx, []kadm.AlterConfig{{Op: kadm.SetConfig, Name: "retention.ms", Value: &changed}}, name)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range resp {
		if r.Err != nil {
			t.Fatalf("alter rejected by broker: %v", r.Err)
		}
	}
	// the broker applies the change asynchronously; poll rather than assume it is instant
	var diffs []string
	for i := 0; i < 50; i++ {
		if diffs, err = b.Drift(ctx, d); err != nil || len(diffs) > 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil || len(diffs) != 1 || !strings.Contains(diffs[0], "retention: approved") {
		t.Fatalf("expected exactly the retention drift, got %v (%v)", diffs, err)
	}

	// Repair on a real broker: configs restored, and a topic with MORE partitions
	// than approved is refused without touching anything.
	if err := b.Repair(ctx, 1, d); err != nil {
		t.Fatalf("repair: %v", err)
	}
	eventually := func(what string, cond func() bool) { // the broker applies changes asynchronously
		t.Helper()
		for i := 0; i < 50; i++ {
			if cond() {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", what)
	}
	eventually("repair to take effect", func() bool { diffs, err := b.Drift(ctx, d); return err == nil && len(diffs) == 0 })
	if _, err := adm.UpdatePartitions(ctx, 8, name); err != nil {
		t.Fatal(err)
	}
	eventually("partitions to grow", func() bool {
		st, err := b.Adm.TopicState(ctx, name)
		return err == nil && st.Partitions == 8
	})
	other := "5"
	_, _ = adm.AlterTopicConfigs(ctx, []kadm.AlterConfig{{Op: kadm.SetConfig, Name: "retention.ms", Value: &other}}, name)
	if err := b.Repair(ctx, 1, d); !errors.Is(err, reconciler.ErrUnrepairable) {
		t.Fatalf("shrinking is impossible, want ErrUnrepairable: %v", err)
	}
}
