package runui

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestStreamWatermarkAndReconnect(t *testing.T) {
	h := NewEventHub(2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveStream(w, r, h)
	}))
	defer srv.Close()
	client := srv.Client()
	client.Timeout = 3 * time.Second
	for _, seq := range []int{1, 3} {
		h.Publish("run.updated", "a", "r", "waiting")
		req, err := http.NewRequest("GET", srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Last-Event-ID", "999")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		reader := bufio.NewReader(resp.Body)
		read := func(want string) {
			t.Helper()
			got, err := reader.ReadString('\n')
			if err != nil || got != want+"\n" {
				t.Fatalf("stream line %q, %v, want %q", got, err, want)
			}
		}
		read(fmt.Sprintf("id: %d", seq))
		read("event: ready")
		read(fmt.Sprintf(`data: {"status":"ok","seq":%d}`, seq))
		read("")
		h.Publish("run.updated", "a", "r", "running")
		read(fmt.Sprintf("id: %d", seq+1))
		read("event: update")
		resp.Body.Close()
	}
}

func TestEventHubSubscribePublishUnsubscribe(t *testing.T) {
	h := NewEventHub(1)
	ch, unsubscribe, err := h.Subscribe()
	if err != nil {
		t.Fatal(err)
	}
	if cap(ch) != streamBufferSize || h.SubscriberCount() != 1 {
		t.Fatalf("unexpected subscription: cap=%d count=%d", cap(ch), h.SubscriberCount())
	}

	h.Publish("run.updated", "env-1", "run-1", "running")
	select {
	case ev := <-ch:
		if ev.Seq != 1 || ev.Topic != "run.updated" || ev.EnvID != "env-1" || ev.RunID != "run-1" || ev.Status != "running" || ev.At == "" {
			t.Fatalf("unexpected event: %+v", ev)
		}
		encoded, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"seq", "topic", "environment", "run_id", "status", "at"} {
			if _, ok := fields[key]; !ok {
				t.Errorf("missing allowlisted field %q in %s", key, encoded)
			}
		}
		if len(fields) != 6 {
			t.Errorf("unexpected event fields in %s", encoded)
		}
	case <-time.After(time.Second):
		t.Fatal("published event was not delivered")
	}

	unsubscribe()
	unsubscribe()
	if h.SubscriberCount() != 0 {
		t.Fatalf("subscriber remains after unsubscribe: %d", h.SubscriberCount())
	}
	if _, ok := <-ch; ok {
		t.Fatal("unsubscribe did not close the subscriber channel")
	}
}

func TestEventHubSlowSubscriberDoesNotBlockPublish(t *testing.T) {
	h := NewEventHub(1)
	ch, unsubscribe, err := h.Subscribe()
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()

	done := make(chan struct{})
	go func() {
		for i := 0; i < 100_000; i++ {
			h.Publish("run.updated", "", "", "")
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("publishing blocked on a slow subscriber")
	}
	if len(ch) != cap(ch) {
		t.Fatalf("slow subscriber buffer should be full: len=%d cap=%d", len(ch), cap(ch))
	}
	if h.SubscriberCount() != 0 {
		t.Fatal("overflow must detach the subscriber so it knows to resynchronize")
	}
	for seq := 1; seq <= streamBufferSize; seq++ {
		if ev := <-ch; ev.Seq != uint64(seq) {
			t.Fatalf("sequence gap: got %d, want %d", ev.Seq, seq)
		}
	}
	if _, ok := <-ch; ok {
		t.Fatal("overflowed stream still open")
	}
	fresh, seq, stop, err := h.subscribe()
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	h.Publish("run.updated", "", "", "")
	if ev := <-fresh; seq != 100000 || ev.Seq != seq+1 {
		t.Fatalf("resubscribe got watermark %d and event %d", seq, ev.Seq)
	}
}

func TestEventHubSubscriberLimit(t *testing.T) {
	h := NewEventHub(1)
	_, unsubscribe, err := h.Subscribe()
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()

	if _, _, err := h.Subscribe(); err == nil || err.Error() != "too many stream subscribers" {
		t.Fatalf("expected subscriber-limit error, got %v", err)
	}
}

func TestEventHubConcurrentPublishAndUnsubscribe(t *testing.T) {
	h := NewEventHub(64)
	const workers = 32
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		ch, unsubscribe, err := h.Subscribe()
		if err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range ch {
			}
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				h.Publish("run.updated", "env", "run", "running")
			}
			unsubscribe()
			unsubscribe()
		}()
	}
	wg.Wait()
	if count := h.SubscriberCount(); count != 0 {
		t.Fatalf("subscribers remain after concurrent unsubscribe: %d", count)
	}
}

func TestEventHubDefaultsAndNilReceiver(t *testing.T) {
	if got := NewEventHub(0).maxSubscribers; got != 32 {
		t.Fatalf("zero limit default = %d, want 32", got)
	}
	if got := NewEventHub(-1).maxSubscribers; got != 32 {
		t.Fatalf("negative limit default = %d, want 32", got)
	}
	var h *EventHub
	h.Publish("ignored", "", "", "")
	if h.SubscriberCount() != 0 {
		t.Fatal("nil hub has subscribers")
	}
}
