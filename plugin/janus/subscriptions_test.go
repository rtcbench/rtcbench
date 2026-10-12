package janus

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rtcbench/rtcbench/pkg/log"
	janus "github.com/rtcbench/rtcbench/plugin/janus/internal"
)

func publisherEvent(ids ...int) *janus.JanusMsg {
	var publishers []any
	for _, id := range ids {
		publishers = append(publishers, map[string]any{"id": float64(id)})
	}
	return &janus.JanusMsg{Sender: 1, PluginData: &janus.PluginData{Data: map[string]any{"publishers": publishers}}}
}

func TestInitialSubscriptionFailureIsReturned(t *testing.T) {
	done := make(chan struct{})
	defer close(done)
	want := errors.New("negotiation failed")
	err := watchPublishers(done, make(chan *janus.JanusMsg), 1, publisherEvent(1),
		func([]map[string]any) error { return want }, log.NewRegistry(nil, nil).NewLogger("test", ""))
	if !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
}

func TestPublisherBurstAndRetryDuringNegotiation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		done := make(chan struct{})
		defer close(done)
		events := make(chan *janus.JanusMsg)
		blocked := make(chan struct{})
		started := make(chan struct{})
		result := make(chan error, 1)
		calls := make(chan []map[string]any, 4)
		attempt := 0
		go func() {
			result <- watchPublishers(done, events, 1, publisherEvent(1), func(streams []map[string]any) error {
				attempt++
				if attempt == 1 {
					close(started)
					<-blocked
					return nil
				}
				calls <- streams
				if attempt == 2 {
					return errors.New("temporary failure")
				}
				return nil
			}, log.NewRegistry(nil, nil).NewLogger("test", ""))
		}()
		<-started
		for id := 2; id <= 101; id++ {
			events <- publisherEvent(id)
		}
		events <- &janus.JanusMsg{Sender: 1, PluginData: &janus.PluginData{Data: map[string]any{"leaving": float64(2)}}}
		synctest.Wait()
		close(blocked)
		if err := <-result; err != nil {
			t.Fatal(err)
		}
		if got := <-calls; len(got) != 99 {
			t.Fatalf("coalesced %d feeds, want 99", len(got))
		}
		synctest.Wait()
		time.Sleep(time.Second)
		if got := <-calls; len(got) != 99 {
			t.Fatalf("retry retained %d feeds, want 99", len(got))
		}
		synctest.Wait()
		select {
		case <-calls:
			t.Fatal("subscribed twice after success")
		default:
		}
	})
}
