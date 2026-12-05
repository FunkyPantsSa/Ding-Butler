package events

import (
	"fmt"
	"testing"
	"time"
)

func TestReplayAfterClipUpdateUsesMessageCursor(t *testing.T) {
	h := NewSSEHub()
	ch := h.Subscribe()
	defer h.Unsubscribe(ch)
	h.Broadcast(SSEMessage{ID: "same_event", ClipStatus: "pending"})
	pending := <-ch
	h.Broadcast(SSEMessage{ID: "same_event", ClipStatus: "ready", ClipURL: "/api/media/clip"})
	ready := <-ch
	if pending.ID == ready.ID {
		t.Fatal("initial alert and ready clip reused the same transport cursor")
	}
	if messages := h.ReplayAfter(pending.ID); len(messages) != 1 || messages[0].ID != ready.ID {
		t.Fatalf("reconnect after alert did not replay exactly its clip update: %+v", messages)
	}
	if messages := h.ReplayAfter(ready.ID); len(messages) != 0 {
		t.Fatalf("reconnect after clip update replayed already received messages: %+v", messages)
	}
}

func TestSlowSubscriberReconnectsBeforeAdvancingPastDroppedClipUpdate(t *testing.T) {
	h := NewSSEHub()
	slow := h.Subscribe()
	fast := h.Subscribe()
	defer h.Unsubscribe(slow)
	defer h.Unsubscribe(fast)
	h.Broadcast(SSEMessage{ID: "event", ClipStatus: "pending"})
	<-fast
	for i := 1; i < cap(slow); i++ {
		h.Broadcast(SSEMessage{ID: fmt.Sprintf("other_%d", i)})
		<-fast
	}
	h.Broadcast(SSEMessage{ID: "event", ClipStatus: "ready", ClipURL: "/api/media/clip"})
	ready := <-fast
	var last SSERecord
	for range cap(slow) {
		last = <-slow
	}
	select {
	case _, open := <-slow:
		if open {
			t.Fatal("slow subscription remained open after losing a clip update")
		}
	case <-time.After(time.Second):
		t.Fatal("slow subscription did not close for replay")
	}
	// The slow connection gets its existing buffered messages then EOF. Its
	// last delivered cursor precedes the ready update, which is still replayable.
	if replay := h.ReplayAfter(last.ID); len(replay) != 1 || replay[0].ID != ready.ID {
		t.Fatalf("missed clip update cannot be replayed after reconnect: %+v", replay)
	}
	h.Unsubscribe(slow) // Handler cleanup is safe after Broadcast closed it.
	h.Broadcast(SSEMessage{ID: "later"})
	if rec := <-fast; rec.ID == "" {
		t.Fatal("closing a slow connection also interrupted a healthy subscriber")
	}
}
