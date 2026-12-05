package events

import (
	"encoding/json"
	"strconv"
	"sync"
)

type SSEMessage struct {
	Type            string         `json:"type"`
	ID              string         `json:"id"`
	EventType       string         `json:"event_type"`
	Severity        string         `json:"severity"`
	StreamID        string         `json:"stream_id"`
	OccurredAt      int64          `json:"occurred_at"`
	SnapshotURL     string         `json:"snapshot_url,omitempty"`
	ClipURL         string         `json:"clip_url,omitempty"`
	ClipMIMEType    string         `json:"clip_mime_type,omitempty"`
	ClipStatus      string         `json:"clip_status,omitempty"`
	ClipStartWallMS int64          `json:"clip_start_wall_ms,omitempty"`
	ClipEndWallMS   int64          `json:"clip_end_wall_ms,omitempty"`
	Status          string         `json:"status,omitempty"`
	Summary         string         `json:"summary"`
	RuleID          string         `json:"rule_id,omitempty"`
	RuleName        string         `json:"rule_name,omitempty"`
	RuleVersion     int            `json:"rule_version,omitempty"`
	TriggerEvidence map[string]any `json:"trigger_evidence,omitempty"`
}

type SSERecord struct {
	ID  string
	Raw []byte
}

type SSEHub struct {
	mu       sync.RWMutex
	clients  map[chan SSERecord]struct{}
	history  []SSERecord
	sequence uint64
}

func NewSSEHub() *SSEHub {
	return &SSEHub{
		clients: make(map[chan SSERecord]struct{}),
	}
}

func (h *SSEHub) Subscribe() chan SSERecord {
	ch := make(chan SSERecord, 32)
	h.mu.Lock()
	h.clients[ch] = struct{}{}
	h.mu.Unlock()
	return ch
}

func (h *SSEHub) Unsubscribe(ch chan SSERecord) {
	h.mu.Lock()
	if _, exists := h.clients[ch]; exists {
		delete(h.clients, ch)
		close(ch)
	}
	h.mu.Unlock()
}

func (h *SSEHub) Broadcast(msg SSEMessage) {
	raw, err := json.Marshal(msg)
	if err != nil {
		return
	}
	h.mu.Lock()
	h.sequence++
	// An event gets another message when its clip is ready. Transport cursors
	// must identify each message rather than reuse the business event ID.
	rec := SSERecord{ID: msg.ID + ":" + strconv.FormatUint(h.sequence, 10), Raw: raw}
	h.history = append(h.history, rec)
	if len(h.history) > 100 {
		h.history = h.history[len(h.history)-100:]
	}
	for ch := range h.clients {
		select {
		case ch <- rec:
		default:
			// A lost terminal clip update would leave this connection showing
			// pending indefinitely. Close it before any later cursor can be
			// delivered, so EventSource reconnects and replays the missed record.
			delete(h.clients, ch)
			close(ch)
		}
	}
	h.mu.Unlock()
}

// ReplayAfter returns buffered SSE events emitted strictly after lastEventID.
func (h *SSEHub) ReplayAfter(lastEventID string) []SSERecord {
	if lastEventID == "" {
		return nil
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	idx := -1
	for i, r := range h.history {
		if r.ID == lastEventID {
			idx = i
			break
		}
	}
	if idx < 0 || idx+1 >= len(h.history) {
		return nil
	}
	out := make([]SSERecord, len(h.history)-idx-1)
	copy(out, h.history[idx+1:])
	return out
}
