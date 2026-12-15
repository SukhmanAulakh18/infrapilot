// Package kafkastore is the Kafka reconciler backend: an approved topic request
// becomes a real topic with the approved partitions, replication factor,
// min.insync.replicas, retention and cleanup policy.
//
// Existence is the convergence criterion, so a topic that exists with different
// settings is treated as done. Drift is DETECTED (partitions, replication
// factor, min.insync.replicas, retention, cleanup policy) and reported, never
// auto-repaired; see reconciler.DriftDetector for why.
package kafkastore

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

// Admin is the two broker operations we need. TopicCreate must treat "already
// exists" as success so applying twice is safe.
type Admin interface {
	CreateTopic(ctx context.Context, partitions int32, rf int16, configs map[string]*string, topic string) error
	TopicExists(ctx context.Context, topic string) (bool, error)
	// TopicState returns the live partitions, replication factor and configs.
	TopicState(ctx context.Context, topic string) (TopicState, error)
	// SetConfigs sets the given topic configs (and touches no others).
	SetConfigs(ctx context.Context, topic string, configs map[string]string) error
	// SetPartitions grows the topic to total partitions. It must not be called
	// with a smaller number: Kafka cannot shrink a topic.
	SetPartitions(ctx context.Context, topic string, total int32) error
	// DeleteTopic removes the topic and its data. A topic that is already gone is success.
	DeleteTopic(ctx context.Context, topic string) error
}

// TopicState is the live shape of a topic.
type TopicState struct {
	Partitions int32
	RF         int16
	Configs    map[string]string
}

type Backend struct {
	Adm   Admin
	Fence reconciler.Fence
}

// Configs converts the approved spec into broker topic configs.
func Configs(sp policy.Request) map[string]*string {
	s := func(v string) *string { return &v }
	c := map[string]*string{
		"min.insync.replicas": s(strconv.Itoa(sp.MinISR)),
		"retention.ms":        s(strconv.FormatInt(int64(sp.RetentionDays)*86400*1000, 10)),
	}
	if sp.CleanupPolicy != "" {
		c["cleanup.policy"] = s(sp.CleanupPolicy)
	}
	return c
}

func (b *Backend) Has(ctx context.Context, d reconciler.Desired) (bool, error) {
	return b.Adm.TopicExists(ctx, d.Spec.Name)
}

// Drift lists every way the live topic differs from the approved spec.
func (b *Backend) Drift(ctx context.Context, d reconciler.Desired) ([]string, error) {
	st, err := b.Adm.TopicState(ctx, d.Spec.Name)
	if err != nil {
		return nil, err
	}
	var out []string
	if st.Partitions != int32(d.Spec.Partitions) {
		out = append(out, reconciler.Differs("partitions", fmt.Sprint(d.Spec.Partitions), fmt.Sprint(st.Partitions)))
	}
	if st.RF != int16(d.Spec.ReplicationFactor) {
		out = append(out, reconciler.Differs("replication factor", fmt.Sprint(d.Spec.ReplicationFactor), fmt.Sprint(st.RF)))
	}
	want := Configs(d.Spec)
	keys := make([]string, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if live, ok := st.Configs[k]; !ok || live != *want[k] {
			out = append(out, reconciler.Differs(configLabel(k), configValue(k, *want[k]), configValue(k, live)))
		}
	}
	return out, nil
}

// configLabel and configValue put a broker setting in the words a team uses: retention in days
// rather than milliseconds.
func configLabel(k string) string {
	switch k {
	case "retention.ms":
		return "retention"
	case "min.insync.replicas":
		return "minimum in-sync replicas"
	case "cleanup.policy":
		return "cleanup policy"
	}
	return k
}

func configValue(k, v string) string {
	if k != "retention.ms" || v == "" {
		return v
	}
	ms, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return v
	}
	const day = int64(24 * 60 * 60 * 1000)
	switch {
	case ms >= day && ms%day == 0:
		n := ms / day
		if n == 1 {
			return "1 day"
		}
		return fmt.Sprintf("%d days", n)
	case ms < 0:
		return "forever"
	}
	return v + " ms"
}

// Repair brings a live topic back to the approved spec. It is all-or-nothing: if
// anything differs that cannot be fixed safely (more partitions than approved,
// or a different replication factor, both of which need a manual reassignment or
// recreation) it changes NOTHING and returns reconciler.ErrUnrepairable. It
// fixes configs, and grows partitions that are fewer than approved. Growing
// partitions changes which partition a given key lands on for new records;
// that is why it is only ever done under an approved repair.
func (b *Backend) Repair(ctx context.Context, token uint64, d reconciler.Desired) error {
	if d.Spec.Type != policy.Kafka {
		return fmt.Errorf("kafka backend cannot repair %q", d.Spec.Type)
	}
	if err := b.Fence.Advance(ctx, token); err != nil {
		return err
	}
	st, err := b.Adm.TopicState(ctx, d.Spec.Name)
	if err != nil {
		return err
	}
	if st.Partitions > int32(d.Spec.Partitions) {
		return fmt.Errorf("%w: topic has %d partitions, approved %d, and Kafka cannot shrink a topic", reconciler.ErrUnrepairable, st.Partitions, d.Spec.Partitions)
	}
	if st.RF != int16(d.Spec.ReplicationFactor) {
		return fmt.Errorf("%w: replication factor is %d, approved %d; changing it needs a partition reassignment", reconciler.ErrUnrepairable, st.RF, d.Spec.ReplicationFactor)
	}
	fix := map[string]string{}
	for k, v := range Configs(d.Spec) {
		if live, ok := st.Configs[k]; !ok || live != *v {
			fix[k] = *v
		}
	}
	if len(fix) > 0 {
		if err := b.Adm.SetConfigs(ctx, d.Spec.Name, fix); err != nil {
			return err
		}
	}
	if st.Partitions < int32(d.Spec.Partitions) {
		return b.Adm.SetPartitions(ctx, d.Spec.Name, int32(d.Spec.Partitions))
	}
	return nil
}

func (b *Backend) Apply(ctx context.Context, token uint64, d reconciler.Desired) error {
	if d.Spec.Type != policy.Kafka {
		return fmt.Errorf("kafka backend cannot apply %q", d.Spec.Type)
	}
	if err := b.Fence.Advance(ctx, token); err != nil {
		return err
	}
	return b.Adm.CreateTopic(ctx, int32(d.Spec.Partitions), int16(d.Spec.ReplicationFactor), Configs(d.Spec), d.Spec.Name)
}

// Retire deletes the approved topic and ALL of its data; it cannot be undone. It
// is only ever called for a retirement that humans approved, names exactly one
// topic (never a pattern), and treats a topic that is already gone as done.
func (b *Backend) Retire(ctx context.Context, token uint64, d reconciler.Desired) error {
	if d.Spec.Type != policy.Kafka {
		return fmt.Errorf("kafka backend cannot retire %q", d.Spec.Type)
	}
	if d.Spec.Name == "" || strings.HasPrefix(d.Spec.Name, "_") || strings.ContainsAny(d.Spec.Name, "*?") {
		return fmt.Errorf("refusing to delete topic %q: not a plain topic name", d.Spec.Name)
	}
	if err := b.Fence.Advance(ctx, token); err != nil {
		return err
	}
	return b.Adm.DeleteTopic(ctx, d.Spec.Name)
}

var (
	_ reconciler.Retirer       = (*Backend)(nil)
	_ reconciler.Backend       = (*Backend)(nil)
	_ reconciler.DriftDetector = (*Backend)(nil)
	_ reconciler.Repairer      = (*Backend)(nil)
)

// FranzAdmin adapts franz-go's admin client to Admin.
type FranzAdmin struct{ C *kadm.Client }

func (f FranzAdmin) CreateTopic(ctx context.Context, p int32, rf int16, cfg map[string]*string, topic string) error {
	resp, err := f.C.CreateTopic(ctx, p, rf, cfg, topic)
	// kadm reports a per-topic failure as the returned error AND in resp.Err.
	// Real brokers showed that "already exists" arrives as the former, so both
	// must be inspected or a second apply fails instead of being a no-op.
	for _, e := range []error{err, resp.Err} {
		if e != nil && !IsAlreadyExists(e) {
			return fmt.Errorf("create topic %q: %w", topic, e)
		}
	}
	return nil
}

func (f FranzAdmin) DeleteTopic(ctx context.Context, topic string) error {
	rs, err := f.C.DeleteTopics(ctx, topic)
	for _, e := range []error{err, rs[topic].Err} {
		if e != nil && !errors.Is(e, kerr.UnknownTopicOrPartition) {
			return fmt.Errorf("delete topic %q: %w", topic, e)
		}
	}
	return nil
}

// IsAlreadyExists reports whether err means the topic is already there.
func IsAlreadyExists(err error) bool { return errors.Is(err, kerr.TopicAlreadyExists) }

func (f FranzAdmin) TopicExists(ctx context.Context, topic string) (bool, error) {
	ds, err := f.C.ListTopics(ctx, topic)
	if err != nil {
		return false, err
	}
	d, ok := ds[topic]
	if !ok {
		return false, nil
	}
	if errors.Is(d.Err, kerr.UnknownTopicOrPartition) {
		return false, nil
	}
	return d.Err == nil, d.Err
}

func (f FranzAdmin) TopicState(ctx context.Context, topic string) (TopicState, error) {
	ds, err := f.C.ListTopics(ctx, topic)
	if err != nil {
		return TopicState{}, err
	}
	d, ok := ds[topic]
	if !ok || d.Err != nil {
		return TopicState{}, fmt.Errorf("describe topic %q: %v", topic, d.Err)
	}
	rcs, err := f.C.DescribeTopicConfigs(ctx, topic)
	if err != nil {
		return TopicState{}, err
	}
	st := TopicState{Partitions: int32(len(d.Partitions)), RF: int16(d.Partitions.NumReplicas()), Configs: map[string]string{}}
	for _, rc := range rcs {
		if rc.Err != nil {
			return TopicState{}, rc.Err
		}
		for _, c := range rc.Configs {
			if c.Value != nil {
				st.Configs[c.Key] = *c.Value
			}
		}
	}
	return st, nil
}

func (f FranzAdmin) SetConfigs(ctx context.Context, topic string, cfg map[string]string) error {
	var alters []kadm.AlterConfig
	for k, v := range cfg {
		v := v
		alters = append(alters, kadm.AlterConfig{Op: kadm.SetConfig, Name: k, Value: &v})
	}
	rs, err := f.C.AlterTopicConfigs(ctx, alters, topic)
	if err != nil {
		return err
	}
	for _, r := range rs {
		if r.Err != nil {
			return fmt.Errorf("alter configs %q: %w", topic, r.Err)
		}
	}
	return nil
}

func (f FranzAdmin) SetPartitions(ctx context.Context, topic string, total int32) error {
	st, err := f.TopicState(ctx, topic)
	if err != nil {
		return err
	}
	if total < st.Partitions {
		return fmt.Errorf("refusing to shrink %q from %d to %d partitions", topic, st.Partitions, total)
	}
	if total == st.Partitions {
		return nil
	}
	rs, err := f.C.UpdatePartitions(ctx, int(total), topic)
	if err != nil {
		return err
	}
	for _, r := range rs {
		if r.Err != nil {
			return fmt.Errorf("add partitions %q: %w", topic, r.Err)
		}
	}
	return nil
}
