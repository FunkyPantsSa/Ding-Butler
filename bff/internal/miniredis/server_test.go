package miniredis

import (
	"context"
	"github.com/redis/go-redis/v9"
	"testing"
	"time"
)

func TestPendingDeliveryAndAcknowledgement(t *testing.T) {
	srv, err := Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	client := redis.NewClient(&redis.Options{Addr: srv.Addr()})
	defer client.Close()
	ctx := context.Background()
	if err := client.XGroupCreateMkStream(ctx, "events", "group", "0").Err(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"2-1", "10-1"} {
		if err := client.XAdd(ctx, &redis.XAddArgs{Stream: "events", ID: id, Values: map[string]any{"data": id}}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	read := func(consumer, id string, count int64) []redis.XStream {
		t.Helper()
		batch, err := client.XReadGroup(ctx, &redis.XReadGroupArgs{Group: "group", Consumer: consumer, Streams: []string{"events", id}, Count: count, Block: -1}).Result()
		if err != nil && err != redis.Nil {
			t.Fatal(err)
		}
		return batch
	}
	batch := read("first", ">", 32)
	if len(batch) != 1 || len(batch[0].Messages) != 2 {
		t.Fatalf("new entries: %+v", batch)
	}
	if got := read("second", "0", 32); len(got) != 0 {
		t.Fatalf("another consumer received pending: %+v", got)
	}
	pending := read("first", "0", 1)
	if len(pending) != 1 || pending[0].Messages[0].ID != "2-1" {
		t.Fatalf("pending order/count: %+v", pending)
	}
	if got, err := client.XAck(ctx, "events", "group", "2-1", "missing").Result(); err != nil || got != 1 {
		t.Fatalf("ack=%d err=%v", got, err)
	}
	pending = read("first", "0", 32)
	if len(pending) != 1 || len(pending[0].Messages) != 1 || pending[0].Messages[0].ID != "10-1" {
		t.Fatalf("pending after ack: %+v", pending)
	}
	if got, err := client.XAck(ctx, "events", "group", "2-1").Result(); err != nil || got != 0 {
		t.Fatalf("duplicate ack=%d err=%v", got, err)
	}
	if got := read("first", ">", 32); len(got) != 0 {
		t.Fatalf("pending delivered as new: %+v", got)
	}
	start := time.Now()
	if _, err := client.XReadGroup(ctx, &redis.XReadGroupArgs{Group: "group", Consumer: "first", Streams: []string{"events", "10-1"}, Block: time.Second}).Result(); err != redis.Nil {
		t.Fatalf("empty pending err=%v", err)
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatal("pending read unexpectedly blocked")
	}
}

func TestTTLAndPTTL(t *testing.T) {
	srv, err := Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	client := redis.NewClient(&redis.Options{Addr: srv.Addr()})
	defer client.Close()
	ctx := context.Background()
	if err := client.Set(ctx, "persistent", "value", 0).Err(); err != nil {
		t.Fatal(err)
	}
	if err := client.Set(ctx, "expiring", "value", 5*time.Second).Err(); err != nil {
		t.Fatal(err)
	}
	if err := client.ZAdd(ctx, "sorted", redis.Z{Score: 1, Member: "member"}).Err(); err != nil {
		t.Fatal(err)
	}
	if err := client.XAdd(ctx, &redis.XAddArgs{Stream: "stream", Values: map[string]any{"data": "value"}}).Err(); err != nil {
		t.Fatal(err)
	}
	srv.mu.Lock()
	srv.kv["expired"] = kvItem{val: "value", expiresAt: time.Now().Add(-time.Second)}
	srv.mu.Unlock()
	for _, command := range []string{"TTL", "PTTL"} {
		for key, want := range map[string]int64{"missing": -2, "expired": -2, "persistent": -1, "sorted": -1, "stream": -1} {
			got, err := client.Do(ctx, command, key).Int64()
			if err != nil || got != want {
				t.Fatalf("%s %s=%d want=%d err=%v", command, key, got, want, err)
			}
		}
	}
	if got, err := client.TTL(ctx, "expiring").Result(); err != nil || got < 4*time.Second || got > 5*time.Second {
		t.Fatalf("TTL=%v err=%v", got, err)
	}
	if got, err := client.PTTL(ctx, "expiring").Result(); err != nil || got < 4*time.Second || got > 5*time.Second {
		t.Fatalf("PTTL=%v err=%v", got, err)
	}
}
