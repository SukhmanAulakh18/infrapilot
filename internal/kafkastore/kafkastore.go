// Package kafkastore is the Kafka reconciler backend: an approved topic request
// becomes a real topic with the approved partitions, replication factor,
// min.insync.replicas, retention and cleanup policy.
//
// Known limit: existence is the convergence criterion. A topic that already
// exists with different settings is treated as done; detecting and repairing
// configuration drift is not implemented.
package kafkastore

import (
	"context"
	"errors"
	"fmt"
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

func (b *Backend) Apply(ctx context.Context, token uint64, d reconciler.Desired) error {
	if d.Spec.Type != policy.Kafka {
		return fmt.Errorf("kafka backend cannot apply %q", d.Spec.Type)
	}
	if err := b.Fence.Advance(ctx, token); err != nil {
		return err
	}
	return b.Adm.CreateTopic(ctx, int32(d.Spec.Partitions), int16(d.Spec.ReplicationFactor), Configs(d.Spec), d.Spec.Name)
}

var _ reconciler.Backend = (*Backend)(nil)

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
