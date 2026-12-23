// Package kafkatest gives integration tests a throwaway topic on the
// compose broker (TEST_KAFKA_BROKERS), deleted when the test ends.
package kafkatest

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"

	"fintech-ledger-playground/internal/kafka"
)

// NewTopic creates a topic with partitions and returns the brokers and its
// name, once the broker's metadata shows every partition with a leader. It
// skips the test if TEST_KAFKA_BROKERS is unset.
//
// The wait matters: a client whose first metadata for the topic comes
// before then (leader not yet elected) asks again only after franz-go's
// MetadataMinAge, 5 s, so its first records wait about 5 s. That is how
// fraud's TestFourTopupsFreezeWithinTwoSeconds measured a 4.87 s freeze
// (and 4.98 s once before) when the relay's first publish came quickly.
func NewTopic(t *testing.T, partitions int32) ([]string, string) {
	t.Helper()
	v := os.Getenv("TEST_KAFKA_BROKERS")
	if v == "" {
		t.Skip("TEST_KAFKA_BROKERS not set; run `make test-integration` with kafka up")
	}
	brokers := kafka.SplitBrokers(v)
	cl, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
	if err != nil {
		t.Fatal(err)
	}
	adm := kadm.NewClient(cl)
	name := strings.NewReplacer("/", ".", " ", "_").Replace(t.Name())
	topic := fmt.Sprintf("test.%s.%d", name, time.Now().UnixNano())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := adm.CreateTopic(ctx, partitions, 1, nil, topic); err != nil {
		t.Fatal(err)
	}
	for {
		if ready(ctx, adm, topic, partitions) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("kafkatest: %s: not every partition has a leader after 20 s", topic)
		case <-time.After(20 * time.Millisecond):
		}
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = adm.DeleteTopics(ctx, topic)
		cl.Close()
	})
	return brokers, topic
}

// ready reports whether the broker's metadata has topic with all its
// partitions, each with a leader.
func ready(ctx context.Context, adm *kadm.Client, topic string, partitions int32) bool {
	md, err := adm.Metadata(ctx, topic)
	if err != nil {
		return false
	}
	td, ok := md.Topics[topic]
	if !ok || td.Err != nil || len(td.Partitions) != int(partitions) {
		return false
	}
	for _, p := range td.Partitions {
		if p.Err != nil || p.Leader < 0 {
			return false
		}
	}
	// A leader in the metadata isn't yet a partition that takes records:
	// the leader answers for its log only once it has created it.
	offs, err := adm.ListEndOffsets(ctx, topic)
	if err != nil {
		return false
	}
	n := 0
	ok = true
	offs.Each(func(o kadm.ListedOffset) {
		n++
		if o.Err != nil {
			ok = false
		}
	})
	return ok && n == int(partitions)
}

// ReadN consumes topic from the start until want records arrive or timeout.
func ReadN(t *testing.T, brokers []string, topic string, want int, timeout time.Duration) []kafka.Message {
	t.Helper()
	c, err := kafka.NewConsumer(brokers, "read-"+topic+fmt.Sprint(time.Now().UnixNano()), topic)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var out []kafka.Message
	for len(out) < want {
		msgs, err := c.Poll(ctx)
		if ctx.Err() != nil {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, msgs...)
	}
	return out
}
