//go:build integration

package kafkatest_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"fintech-ledger-playground/internal/kafka"
	"fintech-ledger-playground/internal/testutil/kafkatest"
)

// A topic from NewTopic takes records at once. Before NewTopic waited for
// the partitions' logs, a producer's first records to it waited about 5 s
// (franz-go's MetadataMinAge) after a refused first attempt, and fraud's
// freeze-latency test failed when that landed on its measured top-ups.
func TestNewTopicTakesRecordsAtOnce(t *testing.T) {
	for round := range 3 {
		brokers, topic := kafkatest.NewTopic(t, 12)
		p, err := kafka.NewProducer(brokers, topic)
		if err != nil {
			t.Fatal(err)
		}
		var recs []kafka.Record
		for i := range 48 { // keys spread over every partition
			recs = append(recs, kafka.Record{Key: fmt.Sprint(i), Value: []byte("x")})
		}
		start := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err = p.Publish(ctx, recs)
		cancel()
		p.Close()
		if err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("round %d: 48 records to a new topic took %v, want under 2s", round, d)
		} else {
			t.Logf("round %d: 48 records to a new 12-partition topic in %v", round, d)
		}
	}
}
