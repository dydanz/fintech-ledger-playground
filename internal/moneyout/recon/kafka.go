package recon

import (
	"context"
	"fmt"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
)

// KafkaTopics reads topics from a timestamp to their end offsets at the
// moment the read starts. It commits nothing and joins no group.
type KafkaTopics struct{ brokers []string }

func NewKafkaTopics(brokers []string) *KafkaTopics { return &KafkaTopics{brokers: brokers} }

func (k *KafkaTopics) Read(ctx context.Context, topic string, from time.Time, fn func(Record) error) error {
	adm, err := kgo.NewClient(kgo.SeedBrokers(k.brokers...))
	if err != nil {
		return err
	}
	defer adm.Close()
	admin := kadm.NewClient(adm)
	starts, err := admin.ListOffsetsAfterMilli(ctx, from.UnixMilli(), topic)
	if err == nil {
		err = starts.Error()
	}
	if err != nil {
		return fmt.Errorf("list %s offsets after %s: %w", topic, from.Format(time.RFC3339), err)
	}
	ends, err := admin.ListEndOffsets(ctx, topic)
	if err == nil {
		err = ends.Error()
	}
	if err != nil {
		return fmt.Errorf("list %s end offsets: %w", topic, err)
	}
	assign := map[int32]kgo.Offset{}
	left := map[int32]int64{} // the end offset each partition must reach
	starts.Each(func(o kadm.ListedOffset) {
		end, ok := ends.Lookup(topic, o.Partition)
		if ok && o.Offset >= 0 && o.Offset < end.Offset {
			assign[o.Partition] = kgo.NewOffset().At(o.Offset)
			left[o.Partition] = end.Offset
		}
	})
	if len(assign) == 0 {
		return nil
	}
	cl, err := kgo.NewClient(kgo.SeedBrokers(k.brokers...), kgo.ConsumePartitions(map[string]map[int32]kgo.Offset{topic: assign}),
		kgo.FetchIsolationLevel(kgo.ReadCommitted()))
	if err != nil {
		return err
	}
	defer cl.Close()
	for len(left) > 0 {
		fetches := cl.PollFetches(ctx)
		if err := ctx.Err(); err != nil {
			return err
		}
		var ferr error
		fetches.EachError(func(_ string, _ int32, err error) { ferr = err })
		if ferr != nil {
			return fmt.Errorf("read %s: %w", topic, ferr)
		}
		var cbErr error
		fetches.EachRecord(func(r *kgo.Record) {
			end, ok := left[r.Partition]
			if !ok || cbErr != nil {
				return
			}
			if r.Offset < end {
				cbErr = fn(Record{Key: string(r.Key), Value: r.Value, Timestamp: r.Timestamp})
			}
			if r.Offset+1 >= end {
				delete(left, r.Partition)
			}
		})
		if cbErr != nil {
			return cbErr
		}
	}
	return nil
}
