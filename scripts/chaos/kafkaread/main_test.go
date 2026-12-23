package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"
)

// capture runs f with os.Stdout redirected and returns what it printed.
func capture(t *testing.T, f func() error) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	ferr := f()
	os.Stdout = old
	w.Close()
	out, _ := io.ReadAll(r)
	if ferr != nil {
		t.Fatal(ferr)
	}
	return string(out)
}

func TestEventsReadsEveryPartitionToItsEnd(t *testing.T) {
	c, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(3, "ledger.events.v1"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	addr := c.ListenAddrs()[0]
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	p, err := kgo.NewClient(kgo.SeedBrokers(addr), kgo.RecordPartitioner(kgo.RoundRobinPartitioner()))
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for i := 0; i < 50; i++ {
		id := fmt.Sprintf("e%02d", i)
		want = append(want, id)
		if err := p.ProduceSync(ctx, &kgo.Record{Topic: "ledger.events.v1", Value: []byte(`{"event_id":"` + id + `"}`)}).FirstErr(); err != nil {
			t.Fatal(err)
		}
	}
	// Not an event: skipped, like check.py's reader did.
	if err := p.ProduceSync(ctx, &kgo.Record{Topic: "ledger.events.v1", Value: []byte("not json")}).FirstErr(); err != nil {
		t.Fatal(err)
	}
	p.Close()

	got := strings.Fields(capture(t, func() error { return events(ctx, addr, "ledger.events.v1") }))
	sort.Strings(got)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("read %d ids %v, want the %d produced", len(got), got, len(want))
	}
}

func TestEventsOnAnEmptyTopic(t *testing.T) {
	c, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(3, "ledger.events.v1"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if out := capture(t, func() error { return events(ctx, c.ListenAddrs()[0], "ledger.events.v1") }); out != "" {
		t.Fatalf("printed %q, want nothing", out)
	}
}

func TestLagPerGroup(t *testing.T) {
	c, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, "ledger.events.v1"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	addr := c.ListenAddrs()[0]
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	p, err := kgo.NewClient(kgo.SeedBrokers(addr))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if err := p.ProduceSync(ctx, &kgo.Record{Topic: "ledger.events.v1", Value: []byte("{}")}).FirstErr(); err != nil {
			t.Fatal(err)
		}
	}
	p.Close()

	// fraud-engine read 3 of the 5 and committed.
	g, err := kgo.NewClient(kgo.SeedBrokers(addr), kgo.ConsumerGroup("fraud-engine"), kgo.ConsumeTopics("ledger.events.v1"),
		kgo.DisableAutoCommit(), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	var read []*kgo.Record
	for len(read) < 3 {
		fs := g.PollRecords(ctx, 3-len(read))
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		read = append(read, fs.Records()...)
	}
	if err := g.CommitRecords(ctx, read...); err != nil {
		t.Fatal(err)
	}
	g.Close()

	if got := capture(t, func() error { return lag(ctx, addr) }); got != "fraud-engine lag 2\n" {
		t.Fatalf("lag printed %q, want %q", got, "fraud-engine lag 2\n")
	}
}
