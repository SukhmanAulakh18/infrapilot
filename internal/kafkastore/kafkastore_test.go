package kafkastore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/twmb/franz-go/pkg/kerr"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

var ctx = context.Background()

type fakeAdmin struct {
	topics  map[string]created
	calls   int
	fail    error
	deleted []string
}
type created struct {
	p   int32
	rf  int16
	cfg map[string]string
}

func (f *fakeAdmin) CreateTopic(_ context.Context, p int32, rf int16, cfg map[string]*string, t string) error {
	f.calls++
	if f.fail != nil {
		return f.fail
	}
	if _, ok := f.topics[t]; ok {
		return nil // already exists is success
	}
	m := map[string]string{}
	for k, v := range cfg {
		m[k] = *v
	}
	f.topics[t] = created{p, rf, m}
	return nil
}
func (f *fakeAdmin) DeleteTopic(_ context.Context, t string) error {
	f.deleted = append(f.deleted, t)
	delete(f.topics, t)
	return nil
}

func (f *fakeAdmin) TopicExists(_ context.Context, t string) (bool, error) {
	_, ok := f.topics[t]
	return ok, nil
}

func (f *fakeAdmin) TopicState(_ context.Context, t string) (TopicState, error) {
	c, ok := f.topics[t]
	if !ok {
		return TopicState{}, errors.New("no such topic")
	}
	return TopicState{Partitions: c.p, RF: c.rf, Configs: c.cfg}, nil
}

func (f *fakeAdmin) SetConfigs(_ context.Context, t string, cfg map[string]string) error {
	f.calls++
	c := f.topics[t]
	for k, v := range cfg {
		c.cfg[k] = v
	}
	f.topics[t] = c
	return nil
}
func (f *fakeAdmin) SetPartitions(_ context.Context, t string, total int32) error {
	f.calls++
	c := f.topics[t]
	c.p = total
	f.topics[t] = c
	return nil
}

type fence struct{ max uint64 }

func (f *fence) Advance(_ context.Context, t uint64) error {
	if t < f.max {
		return reconciler.ErrStaleToken
	}
	f.max = t
	return nil
}

func spec() policy.Request {
	return policy.Request{Type: policy.Kafka, Tenant: "acme", Tier: "B", Env: policy.Prod, Name: "acme.orders.events",
		Partitions: 12, ReplicationFactor: 3, MinISR: 2, RetentionDays: 7, CleanupPolicy: "delete"}
}

func setup() (*Backend, *fakeAdmin, *fence) {
	a, f := &fakeAdmin{topics: map[string]created{}}, &fence{}
	return &Backend{Adm: a, Fence: f}, a, f
}

func TestApplyCreatesTopicWithApprovedSettings(t *testing.T) {
	b, a, _ := setup()
	d := reconciler.Desired{ID: "r1", Spec: spec()}
	if err := b.Apply(ctx, 1, d); err != nil {
		t.Fatal(err)
	}
	got := a.topics["acme.orders.events"]
	if got.p != 12 || got.rf != 3 || got.cfg["min.insync.replicas"] != "2" ||
		got.cfg["retention.ms"] != "604800000" || got.cfg["cleanup.policy"] != "delete" {
		t.Fatalf("%+v", got)
	}
	if has, _ := b.Has(ctx, d); !has {
		t.Fatal("must exist after apply")
	}
}

func TestApplyTwiceLeavesOneTopic(t *testing.T) {
	b, a, _ := setup()
	d := reconciler.Desired{ID: "r1", Spec: spec()}
	for i := 0; i < 3; i++ {
		if err := b.Apply(ctx, 1, d); err != nil {
			t.Fatal(err)
		}
	}
	if len(a.topics) != 1 {
		t.Fatalf("%d topics", len(a.topics))
	}
}

func TestStaleTokenNeverReachesTheBroker(t *testing.T) {
	b, a, f := setup()
	f.max = 5
	if err := b.Apply(ctx, 2, reconciler.Desired{ID: "r", Spec: spec()}); !errors.Is(err, reconciler.ErrStaleToken) || a.calls != 0 {
		t.Fatalf("err=%v calls=%d", err, a.calls)
	}
}

func TestRefusesOtherTypesAndSurfacesBrokerErrors(t *testing.T) {
	b, a, _ := setup()
	if err := b.Apply(ctx, 1, reconciler.Desired{ID: "r", Spec: policy.Request{Type: policy.ES}}); err == nil {
		t.Fatal("kafka backend applied an ES spec")
	}
	a.fail = errors.New("not enough brokers")
	if err := b.Apply(ctx, 1, reconciler.Desired{ID: "r", Spec: spec()}); err == nil {
		t.Fatal("broker error swallowed")
	}
}

func TestAlreadyExistsIsRecognizedPlainOrWrapped(t *testing.T) {
	if !IsAlreadyExists(kerr.TopicAlreadyExists) || !IsAlreadyExists(fmt.Errorf("x: %w", kerr.TopicAlreadyExists)) {
		t.Fatal("already-exists must be recognized")
	}
	if IsAlreadyExists(kerr.InvalidReplicationFactor) || IsAlreadyExists(nil) {
		t.Fatal("other errors must not be swallowed")
	}
}

func TestDriftIsReportedPerSettingAndCleanTopicReportsNone(t *testing.T) {
	b, a, _ := setup()
	d := reconciler.Desired{ID: "r1", Spec: spec()}
	if err := b.Apply(context.Background(), 1, d); err != nil {
		t.Fatal(err)
	}
	if diffs, err := b.Drift(context.Background(), d); err != nil || len(diffs) != 0 {
		t.Fatalf("freshly applied topic must not drift: %v %v", diffs, err)
	}
	c := a.topics[d.Spec.Name]
	c.p, c.cfg["min.insync.replicas"], c.cfg["retention.ms"] = 6, "1", "1"
	a.topics[d.Spec.Name] = c
	diffs, _ := b.Drift(context.Background(), d)
	joined := strings.Join(diffs, "|")
	for _, want := range []string{"partitions: approved 12, live 6", "minimum in-sync replicas: approved 2, live 1", "retention: approved 7 days, live 1 ms"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %v", want, diffs)
		}
	}
	if len(diffs) != 3 {
		t.Errorf("expected exactly 3 diffs, got %v", diffs)
	}
}

func TestReconcilerSurfacesDriftWithoutRepairingIt(t *testing.T) {
	b, a, _ := setup()
	d := reconciler.Desired{ID: "r1", Spec: spec()}
	_ = b.Apply(context.Background(), 1, d)
	c := a.topics[d.Spec.Name]
	c.p = 3
	a.topics[d.Spec.Name] = c
	calls := a.calls
	src := reconciler.SourceFunc(func(context.Context) ([]reconciler.Desired, error) { return []reconciler.Desired{d}, nil })
	res, err := reconciler.New(src, b, 1, 3).Pass(context.Background())
	if err != nil || len(res.Drifted) != 1 || res.Drifted[0].ID != "r1" {
		t.Fatalf("%+v %v", res, err)
	}
	if a.calls != calls || a.topics[d.Spec.Name].p != 3 {
		t.Fatal("drift must be reported, never auto-repaired")
	}
}

func applied(t *testing.T) (*Backend, *fakeAdmin, reconciler.Desired) {
	t.Helper()
	b, a, _ := setup()
	d := reconciler.Desired{ID: "r1", Spec: spec()}
	if err := b.Apply(context.Background(), 1, d); err != nil {
		t.Fatal(err)
	}
	return b, a, d
}

func TestRepairRestoresConfigsAndGrowsPartitions(t *testing.T) {
	b, a, d := applied(t)
	c := a.topics[d.Spec.Name]
	c.p, c.cfg["min.insync.replicas"], c.cfg["retention.ms"] = 6, "1", "1000"
	a.topics[d.Spec.Name] = c
	if err := b.Repair(context.Background(), 2, d); err != nil {
		t.Fatal(err)
	}
	if diffs, _ := b.Drift(context.Background(), d); len(diffs) != 0 {
		t.Fatalf("still drifted after repair: %v", diffs)
	}
	if err := b.Repair(context.Background(), 2, d); err != nil { // idempotent
		t.Fatal(err)
	}
}

func TestRepairRefusesWhatItCannotDoSafelyAndChangesNothing(t *testing.T) {
	for name, mutate := range map[string]func(*created){
		"more partitions than approved": func(c *created) { c.p = 24; c.cfg["retention.ms"] = "1" },
		"different replication factor":  func(c *created) { c.rf = 2; c.cfg["retention.ms"] = "1" },
	} {
		b, a, d := applied(t)
		c := a.topics[d.Spec.Name]
		mutate(&c)
		a.topics[d.Spec.Name] = c
		calls := a.calls
		err := b.Repair(context.Background(), 2, d)
		if !errors.Is(err, reconciler.ErrUnrepairable) {
			t.Fatalf("%s: %v", name, err)
		}
		if a.calls != calls || a.topics[d.Spec.Name].cfg["retention.ms"] != "1" {
			t.Fatalf("%s: a refused repair must change nothing (even the fixable config)", name)
		}
	}
}

func TestRepairIsFencedAndTypeChecked(t *testing.T) {
	b, a, d := applied(t)
	c := a.topics[d.Spec.Name]
	c.cfg["retention.ms"] = "1"
	a.topics[d.Spec.Name] = c
	_ = b.Fence.Advance(context.Background(), 9)
	if err := b.Repair(context.Background(), 2, d); !errors.Is(err, reconciler.ErrStaleToken) {
		t.Fatalf("%v", err)
	}
	if a.topics[d.Spec.Name].cfg["retention.ms"] != "1" {
		t.Fatal("a stale writer changed the topic")
	}
	d.Spec.Type = policy.Redis
	if err := b.Repair(context.Background(), 20, d); err == nil {
		t.Fatal("wrong type accepted")
	}
}

func TestRetireDeletesExactlyTheApprovedTopicAndIsRepeatable(t *testing.T) {
	b, a, f := setup()
	d := reconciler.Desired{ID: "req-9", Spec: policy.Request{Type: policy.Kafka, Name: "acme.orders.events", Partitions: 3, ReplicationFactor: 3, MinISR: 2, RetentionDays: 7}}
	if err := b.Apply(ctx, 1, d); err != nil {
		t.Fatal(err)
	}
	if err := b.Retire(ctx, 2, d); err != nil {
		t.Fatal(err)
	}
	if len(a.deleted) != 1 || a.deleted[0] != "acme.orders.events" {
		t.Fatalf("must delete exactly the approved topic, got %v", a.deleted)
	}
	if ok, _ := b.Has(ctx, d); ok {
		t.Error("the topic should be gone")
	}
	if err := b.Retire(ctx, 2, d); err != nil { // a second run (a retried pass) is fine
		t.Errorf("retiring twice must be a no-op, got %v", err)
	}
	if f.max < 2 {
		t.Errorf("a retire must go through the fence: highest token %d", f.max)
	}
}

func TestRetireRefusesNamesThatCouldMatchMoreThanOneTopicOrAnInternalOne(t *testing.T) {
	b, a, _ := setup()
	for _, name := range []string{"", "_schemas", "__consumer_offsets", "acme.*", "acme.orders.?"} {
		d := reconciler.Desired{Spec: policy.Request{Type: policy.Kafka, Name: name}}
		if err := b.Retire(ctx, 1, d); err == nil {
			t.Errorf("%q must be refused", name)
		}
	}
	if len(a.deleted) != 0 {
		t.Errorf("nothing may be deleted for those names, got %v", a.deleted)
	}
}

// Retention is told in days, the unit a team thinks in, and an unset or odd value is still shown honestly.
func TestDriftWordsRetentionInDaysAndSaysWhenASettingIsNotSet(t *testing.T) {
	for in, want := range map[string]string{"86400000": "1 day", "2592000000": "30 days", "90000000": "90000000 ms", "-1": "forever", "": "", "abc": "abc"} {
		if got := configValue("retention.ms", in); got != want {
			t.Errorf("retention.ms %q: got %q, want %q", in, got, want)
		}
	}
	if got := configValue("cleanup.policy", "compact"); got != "compact" {
		t.Errorf("other settings are shown as they are: %q", got)
	}
	if got := reconciler.Differs("retention", "1 day", ""); got != "retention: approved 1 day, live not set" {
		t.Errorf("%q", got)
	}
}
