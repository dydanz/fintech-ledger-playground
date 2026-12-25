//go:build integration

package kafka_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"fintech-ledger-playground/internal/kafka"
	"fintech-ledger-playground/internal/testutil/kafkatest"
)

func TestProduceConsumeRoundTrip(t *testing.T) {
	brokers, topic := kafkatest.NewTopic(t, 12)
	p, err := kafka.NewProducer(brokers, topic)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var recs []kafka.Record
	for i := range 20 { // two keys, interleaved
		key := []string{"acct-a", "acct-b"}[i%2]
		recs = append(recs, kafka.Record{Key: key, Value: []byte(fmt.Sprintf(`{"n":%d}`, i)),
			Headers: map[string]string{"event_type": "TransactionSettled", "traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"}})
	}
	if err := p.Publish(ctx, recs); err != nil {
		t.Fatal(err)
	}

	c, err := kafka.NewConsumer(brokers, "test-"+topic, topic)
	if err != nil {
		t.Fatal(err)
	}
	var got []kafka.Message
	for len(got) < len(recs) {
		msgs, err := c.Poll(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, msgs...)
	}
	partition := map[string]int32{}
	last := map[string]int{}
	for _, m := range got {
		if p, ok := partition[m.Key]; ok && p != m.Partition {
			t.Fatalf("key %s on partitions %d and %d", m.Key, p, m.Partition)
		}
		partition[m.Key] = m.Partition
		var n int
		fmt.Sscanf(string(m.Value), `{"n":%d}`, &n)
		if prev, ok := last[m.Key]; ok && n <= prev {
			t.Fatalf("key %s out of order: %d after %d", m.Key, n, prev)
		}
		last[m.Key] = n
		if m.Headers["event_type"] != "TransactionSettled" || m.Headers["traceparent"] == "" {
			t.Fatalf("headers = %v", m.Headers)
		}
	}
	if err := c.Commit(ctx, got); err != nil {
		t.Fatal(err)
	}
	c.Close()

	// The committed group resumes after the batch: nothing is re-delivered.
	if err := p.Publish(ctx, []kafka.Record{{Key: "acct-a", Value: []byte(`{"n":99}`)}}); err != nil {
		t.Fatal(err)
	}
	c2, err := kafka.NewConsumer(brokers, "test-"+topic, topic)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	msgs, err := c2.Poll(ctx)
	if err != nil || len(msgs) != 1 || string(msgs[0].Value) != `{"n":99}` {
		t.Fatalf("after commit: %v %v", msgs, err)
	}
}

// Without a commit, a restarted consumer gets the batch again (at-least-once).
func TestUncommittedIsRedelivered(t *testing.T) {
	brokers, topic := kafkatest.NewTopic(t, 1)
	p, _ := kafka.NewProducer(brokers, topic)
	defer p.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := p.Publish(ctx, []kafka.Record{{Key: "k", Value: []byte("one")}}); err != nil {
		t.Fatal(err)
	}
	for attempt := range 2 {
		c, err := kafka.NewConsumer(brokers, "redeliver-"+topic, topic)
		if err != nil {
			t.Fatal(err)
		}
		msgs, err := c.Poll(ctx)
		if err != nil || len(msgs) != 1 || string(msgs[0].Value) != "one" {
			t.Fatalf("attempt %d: %v %v", attempt, msgs, err)
		}
		c.Close() // no Commit
	}
}

func TestPublishToMissingTopicFails(t *testing.T) {
	brokers, _ := kafkatest.NewTopic(t, 1)
	p, _ := kafka.NewProducer(brokers, "does.not.exist", kgo.RecordDeliveryTimeout(3*time.Second))
	defer p.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := p.Publish(ctx, []kafka.Record{{Key: "k", Value: []byte("x")}}); err == nil {
		t.Fatal("published to a topic that doesn't exist (auto-create must be off)")
	}
}

// A consumer that has just joined its group reads a partition's first record
// within FetchMaxWait, even when the record arrives while the group is still
// assigning partitions: franz-go then holds a fetch for the partitions it
// already had, and the new one waits for that fetch to return. With
// franz-go's default 5 s wait, about 1 in 70 such rounds took 5 s
// (TestFourTopupsFreezeWithinTwoSeconds's outliers).
func TestNewConsumerReadsANewlyAssignedPartitionSoon(t *testing.T) {
	var (
		p   *kgo.Client
		err error
	)
	limit := kafka.FetchMaxWait + time.Second
	var slowest time.Duration
	for round := range 60 {
		// A new topic each round: a partition with older records would end
		// the held fetch at once and hide the wait.
		brokers, topic := kafkatest.NewTopic(t, 12)
		if p == nil {
			if p, err = kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.RecordPartitioner(kgo.ManualPartitioner())); err != nil {
				t.Fatal(err)
			}
			defer p.Close()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		c, err := kafka.NewConsumer(brokers, "assigned-"+topic, topic)
		if err != nil {
			t.Fatal(err)
		}
		got := make(chan time.Time, 1)
		go func() {
			for ctx.Err() == nil {
				if msgs, _ := c.Poll(ctx); len(msgs) > 0 {
					got <- time.Now()
					return
				}
			}
		}()
		// While the group assigns the partitions and loads their offsets.
		time.Sleep(time.Duration(round%40) * time.Millisecond)
		sent := time.Now()
		if err := p.ProduceSync(ctx, &kgo.Record{Topic: topic, Partition: int32(round % 12), Value: []byte("x")}).FirstErr(); err != nil {
			t.Fatal(err)
		}
		select {
		case at := <-got:
			if d := at.Sub(sent); d > slowest {
				slowest = d
			}
		case <-ctx.Done():
			t.Fatalf("round %d: the record wasn't read in 15 s", round)
		}
		cancel()
		c.Close()
	}
	t.Logf("slowest first read over 60 consumers: %v", slowest)
	if slowest > limit {
		t.Fatalf("slowest first read %v, want under %v", slowest, limit)
	}
}
