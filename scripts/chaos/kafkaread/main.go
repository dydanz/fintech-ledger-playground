// Command kafkaread reads Kafka for the chaos drills on kind
// (scripts/chaos/run-k8s.sh) from this machine, through the data node's
// NodePort listener `host` (127.0.0.1:19094), not from inside the broker's
// container: a Kafka CLI's JVM there shares the broker's 1 GiB limit, and the
// first runs on kind got the broker OOM-killed reading 100,000 events.
//
//	kafkaread -topic ledger.events.v1 events   # every record's event_id, from the start to the end as of now
//	kafkaread lag                              # each consumer group's lag, summed over its partitions
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
)

func main() {
	brokers := flag.String("brokers", "127.0.0.1:19094", "bootstrap server")
	topic := flag.String("topic", "ledger.events.v1", "topic (events)")
	timeout := flag.Duration("timeout", 2*time.Minute, "give up after this long")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	var err error
	switch flag.Arg(0) {
	case "events":
		err = events(ctx, *brokers, *topic)
	case "lag":
		err = lag(ctx, *brokers)
	default:
		err = fmt.Errorf("usage: kafkaread [flags] events|lag")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "kafkaread:", err)
		os.Exit(1)
	}
}

// events prints the event_id of every record of topic, up to each
// partition's end offset when it starts.
func events(ctx context.Context, brokers, topic string) error {
	admin, err := kgo.NewClient(kgo.SeedBrokers(brokers))
	if err != nil {
		return err
	}
	ends, err := kadm.NewClient(admin).ListEndOffsets(ctx, topic)
	admin.Close()
	if err != nil {
		return fmt.Errorf("end offsets: %w", err)
	}
	if ends.Error() != nil {
		return fmt.Errorf("end offsets: %w", ends.Error())
	}
	left := map[int32]int64{}
	offsets := map[int32]kgo.Offset{}
	ends.Each(func(o kadm.ListedOffset) {
		if o.Offset > 0 {
			left[o.Partition] = o.Offset
			offsets[o.Partition] = kgo.NewOffset().AtStart()
		}
	})
	if len(left) == 0 {
		return nil
	}
	cl, err := kgo.NewClient(kgo.SeedBrokers(brokers),
		kgo.ConsumePartitions(map[string]map[int32]kgo.Offset{topic: offsets}))
	if err != nil {
		return err
	}
	defer cl.Close()
	for len(left) > 0 {
		fs := cl.PollFetches(ctx)
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%d partitions not read to the end: %w", len(left), err)
		}
		for _, e := range fs.Errors() {
			return fmt.Errorf("fetch %s/%d: %w", e.Topic, e.Partition, e.Err)
		}
		fs.EachRecord(func(r *kgo.Record) {
			end, open := left[r.Partition]
			if !open || r.Offset >= end {
				return
			}
			var ev struct {
				EventID string `json:"event_id"`
			}
			if json.Unmarshal(r.Value, &ev) == nil && ev.EventID != "" {
				fmt.Println(ev.EventID)
			}
			if r.Offset+1 >= end {
				delete(left, r.Partition)
			}
		})
	}
	return nil
}

// lag prints "<group> lag <n>" for every consumer group.
func lag(ctx context.Context, brokers string) error {
	cl, err := kgo.NewClient(kgo.SeedBrokers(brokers))
	if err != nil {
		return err
	}
	defer cl.Close()
	adm := kadm.NewClient(cl)
	groups, err := adm.ListGroups(ctx)
	if err != nil {
		return fmt.Errorf("list groups: %w", err)
	}
	lags, err := adm.Lag(ctx, groups.Groups()...)
	if err != nil {
		return fmt.Errorf("lag: %w", err)
	}
	names := make([]string, 0, len(lags))
	for g := range lags {
		names = append(names, g)
	}
	sort.Strings(names)
	for _, g := range names {
		l := lags[g]
		if l.Error() != nil {
			return fmt.Errorf("group %s: %w", g, l.Error())
		}
		fmt.Printf("%s lag %d\n", g, l.Lag.Total())
	}
	return nil
}
