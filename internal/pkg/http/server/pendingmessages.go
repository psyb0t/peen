package server

import (
	"sync"

	"github.com/google/uuid"
)

// pendingMessages counts the WebSocket messages accepted for each session and
// not yet finished. Each one holds a goroutine and its decoded request,
// images included, from the frame's arrival until the worker admits it, and
// nothing else bounds them while earlier messages wait. The zero value is
// ready to use.
type pendingMessages struct {
	mutex  sync.Mutex
	counts map[uuid.UUID]int
}

// acquire takes one place for sessionID. It reports false, taking none, when
// the session already has webSocketMaxPendingMessages in flight.
func (p *pendingMessages) acquire(sessionID uuid.UUID) bool {
	p.mutex.Lock()
	defer p.mutex.Unlock()

	if p.counts == nil {
		p.counts = map[uuid.UUID]int{}
	}

	if p.counts[sessionID] >= webSocketMaxPendingMessages {
		return false
	}

	p.counts[sessionID]++

	return true
}

// release gives back a place acquire took. A session with none left is
// forgotten, so the map holds only sessions with messages in flight.
func (p *pendingMessages) release(sessionID uuid.UUID) {
	p.mutex.Lock()
	defer p.mutex.Unlock()

	if p.counts[sessionID] <= 1 {
		delete(p.counts, sessionID)

		return
	}

	p.counts[sessionID]--
}
