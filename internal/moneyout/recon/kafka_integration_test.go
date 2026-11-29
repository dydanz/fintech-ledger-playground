//go:build integration

package recon_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"fintech-ledger-playground/internal/kafka"
	"fintech-ledger-playground/internal/moneyout/recon"
	"fintech-ledger-playground/internal/testutil/kafkatest"
)

// The reader returns every record from the timestamp to the end offsets at
// the start of the read, across partitions, and then stops.
func TestKafkaTopicsReadsFromATime(t *testing.T) {
	brokers, topic := kafkatest.NewTopic(t, 3)
	p, err := kafka.NewProducer(brokers, topic)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	publish := func(prefix string, n int) {
		recs := make([]kafka.Record, n)
		for i := range recs {
			recs[i] = kafka.Record{Topic: topic, Key: fmt.Sprintf("%s-%d", prefix, i), Value: []byte(prefix)}
		}
		if err := p.Publish(ctx, recs); err != nil {
			t.Fatal(err)
		}
	}
	publish("old", 5)
	time.Sleep(1100 * time.Millisecond)
	from := time.Now()
	time.Sleep(100 * time.Millisecond)
	publish("new", 12)

	got := map[string]bool{}
	if err := recon.NewKafkaTopics(brokers).Read(ctx, topic, from, func(r recon.Record) error {
		if string(r.Value) != "new" || r.Timestamp.Before(from) {
			t.Errorf("read %s (%s) from before %s", r.Key, r.Value, from)
		}
		got[r.Key] = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 12 {
		t.Fatalf("read %d new records, want 12", len(got))
	}
	// After the last record: nothing, and it returns at once.
	start := time.Now()
	n := 0
	if err := recon.NewKafkaTopics(brokers).Read(ctx, topic, time.Now().Add(time.Second), func(recon.Record) error { n++; return nil }); err != nil || n != 0 {
		t.Fatalf("future read: %d records, %v", n, err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("an empty read waited")
	}
}
