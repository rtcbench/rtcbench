package internal

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/rtcbench/rtcbench/pkg/log"
)

func TestEventBurstDoesNotBlockTransactions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		reply := make(chan *JanusMsg, 1)
		s := &Session{ctx: ctx, eventsC: make(chan *JanusMsg, 64), wake: make(chan struct{}, 1),
			pending: map[string]chan *JanusMsg{"reply": reply}}
		go s.deliverEvents()
		for i := range 200 {
			s.dispatch(&JanusMsg{Sender: int64(i)})
		}
		s.dispatch(&JanusMsg{Transaction: "reply"})
		if (<-reply).Transaction != "reply" {
			t.Fatal("transaction lost behind publisher events")
		}
		for i := range 200 {
			if got := <-s.Events(); got.Sender != int64(i) {
				t.Fatalf("event %d became %d", i, got.Sender)
			}
		}
	})
}

func TestCloseDestroysSessionOnce(t *testing.T) {
	var destroyed atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			<-r.Context().Done()
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body["janus"] == "destroy" && r.URL.Path == "/42" {
			destroyed.Add(1)
		}
		_, _ = w.Write([]byte(`{"janus":"success"}`))
	}))
	defer server.Close()
	s := NewSession(context.Background(), NewClient(server.Client(), server.URL), 42,
		log.NewRegistry(nil, nil).NewLogger("test", ""), false)
	for range 2 {
		s.Close()
	}
	if destroyed.Load() != 1 {
		t.Fatalf("destroy requests = %d", destroyed.Load())
	}
	s.dispatch(&JanusMsg{})
	if len(s.events) != 0 {
		t.Fatal("sender-only session retained publisher events")
	}
}
