package runui

import (
	"errors"
	"sync"
	"time"
)

// StreamEvent is the allowlisted metadata sent to live stream subscribers.
// It deliberately contains no commands, paths, environment variables, or outputs.
type StreamEvent struct {
	Seq    uint64 `json:"seq"`
	Topic  string `json:"topic"`
	RunID  string `json:"run_id,omitempty"`
	EnvID  string `json:"environment,omitempty"`
	Status string `json:"status,omitempty"`
	At     string `json:"at"`
}

const streamBufferSize = 16

// EventHub publishes allowlisted live events to a bounded set of subscribers.
type EventHub struct {
	mu             sync.Mutex
	seq            uint64
	nextSubscriber uint64
	maxSubscribers int
	subscribers    map[uint64]chan StreamEvent
}

// NewEventHub creates a hub with the requested subscriber limit. A non-positive
// limit selects the default of 32 subscribers.
func NewEventHub(maxSubscribers int) *EventHub {
	if maxSubscribers <= 0 {
		maxSubscribers = 32
	}
	return &EventHub{
		maxSubscribers: maxSubscribers,
		subscribers:    make(map[uint64]chan StreamEvent),
	}
}

// Subscribe adds a buffered subscriber and returns an idempotent unsubscribe
// function. A full hub rejects new subscriptions rather than evicting clients.
func (h *EventHub) Subscribe() (<-chan StreamEvent, func(), error) {
	ch, _, stop, err := h.subscribe()
	return ch, stop, err
}

// Capture the watermark while subscribing. The first event on ch is the
// next sequence, even when a publisher is racing the initial view read.
func (h *EventHub) subscribe() (<-chan StreamEvent, uint64, func(), error) {
	if h == nil {
		return nil, 0, nil, errors.New("event hub is nil")
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.subscribers) >= h.maxSubscribers {
		return nil, 0, nil, errors.New("too many stream subscribers")
	}

	h.nextSubscriber++
	id := h.nextSubscriber
	ch := make(chan StreamEvent, streamBufferSize)
	h.subscribers[id] = ch

	var once sync.Once
	unsubscribe := func() {
		once.Do(func() {
			h.mu.Lock()
			if _, ok := h.subscribers[id]; ok {
				delete(h.subscribers, id)
				close(ch)
			}
			h.mu.Unlock()
		})
	}
	return ch, h.seq, unsubscribe, nil
}

// Publish broadcasts metadata without waiting for slow subscribers. Events
// arrive in order. A subscriber that falls behind receives EOF after its
// last contiguous event and must subscribe again and read a fresh view.
func (h *EventHub) Publish(topic, envID, runID, status string) {
	if h == nil {
		return
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	h.seq++
	ev := StreamEvent{
		Seq:    h.seq,
		Topic:  topic,
		EnvID:  envID,
		RunID:  runID,
		Status: status,
		At:     time.Now().UTC().Format(time.RFC3339Nano),
	}

	for id, ch := range h.subscribers {
		select {
		case ch <- ev:
		default:
			delete(h.subscribers, id)
			close(ch)
		}
	}
}

// SubscriberCount returns the current number of active subscribers.
func (h *EventHub) SubscriberCount() int {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subscribers)
}
