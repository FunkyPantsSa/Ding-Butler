package events

import "testing"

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
