package api

import (
	"sync"

	indexersync "github.com/whoyoujoshin/aether/indexer/sync"
)

// Hub fans live indexed events out to SSE subscribers. A slow client is
// dropped rather than blocking the syncer.
type Hub struct {
	mu   sync.Mutex
	subs map[chan indexersync.Event]struct{}
}

func NewHub() *Hub {
	return &Hub{subs: map[chan indexersync.Event]struct{}{}}
}

func (h *Hub) Publish(ev indexersync.Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (h *Hub) Subscribe() chan indexersync.Event {
	ch := make(chan indexersync.Event, 32)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch
}

func (h *Hub) Unsubscribe(ch chan indexersync.Event) {
	h.mu.Lock()
	if _, ok := h.subs[ch]; ok {
		delete(h.subs, ch)
		close(ch)
	}
	h.mu.Unlock()
}
