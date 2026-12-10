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
		out = append(out, fmt.Sprintf("partitions: approved %d, live %d", d.Spec.Partitions, st.Partitions))
	}
	if st.RF != int16(d.Spec.ReplicationFactor) {
		out = append(out, fmt.Sprintf("replication_factor: approved %d, live %d", d.Spec.ReplicationFactor, st.RF))
	}
	want := Configs(d.Spec)
	keys := make([]string, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if live, ok := st.Configs[k]; !ok || live != *want[k] {
			out = append(out, fmt.Sprintf("%s: approved %s, live %q", k, *want[k], live))
		}
	}
	return out, nil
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

var (
	_ reconciler.Backend       = (*Backend)(nil)
	_ reconciler.DriftDetector = (*Backend)(nil)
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
