package diagnostics

import (
	"log"
	"sync"
	"time"
)

// FailureLog bounds repetitive diagnostics and reports recovery after a later
// successful operation. Callers must pass only safe, preformatted fields and
// a classified reason; raw external error text is never accepted here.
type FailureLog struct {
	mu          sync.Mutex
	logger      *log.Logger
	repeatAfter time.Duration
	active      map[string]failureState
}

type failureState struct {
	first time.Time
	last  time.Time
	count int
}

func NewFailureLog(logger *log.Logger) *FailureLog {
	if logger == nil {
		logger = log.Default()
	}
	return &FailureLog{
		logger:      logger,
		repeatAfter: 30 * time.Second,
		active:      make(map[string]failureState),
	}
}

// Failed records the first failure and then at most one summary per interval.
func (f *FailureLog) Failed(key, fields, reason string) {
	if f == nil {
		return
	}
	now := time.Now()
	f.mu.Lock()
	state, exists := f.active[key]
	if !exists {
		state.first = now
	}
	state.count++
	shouldLog := !exists || now.Sub(state.last) >= f.repeatAfter
	if shouldLog {
		state.last = now
	}
	f.active[key] = state
	f.mu.Unlock()
	if shouldLog {
		f.logger.Printf("%s status=failed reason=%q failures=%d outage_ms=%d", fields, reason, state.count, now.Sub(state.first).Milliseconds())
	}
}

// Recovered reports the length and number of failures in an ended outage.
func (f *FailureLog) Recovered(key, fields string) {
	if f == nil {
		return
	}
	f.mu.Lock()
	state, exists := f.active[key]
	if exists {
		delete(f.active, key)
	}
	f.mu.Unlock()
	if exists {
		f.logger.Printf("%s status=recovered failures=%d outage_ms=%d", fields, state.count, time.Since(state.first).Milliseconds())
	}
}
