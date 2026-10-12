package internal

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/rtcbench/rtcbench/pkg/log"
)

// Session manages one Janus HTTP session: runs an event-poll loop and
// dispatches events to pending transactions.
type Session struct {
	client    *Client
	sessionID int64
	log       *log.Logger
	mu        sync.Mutex
	pending   map[string]chan *JanusMsg
	eventsC   chan *JanusMsg
	events    []*JanusMsg
	wake      chan struct{}
	closeOnce sync.Once
	ctx       context.Context
	cancel    context.CancelFunc
}

func NewSession(ctx context.Context, client *Client, sessionID int64, log *log.Logger, receiveEvents bool) *Session {
	ctx, cancel := context.WithCancel(ctx)
	s := &Session{
		client:    client,
		sessionID: sessionID,
		log:       log,
		pending:   make(map[string]chan *JanusMsg),
		wake:      make(chan struct{}, 1),
		ctx:       ctx,
		cancel:    cancel,
	}
	if receiveEvents {
		s.eventsC = make(chan *JanusMsg, 64)
		go s.deliverEvents()
	}
	go s.loop()
	return s
}

// Send sends a message to the given handle and waits (up to 30s) for the
// corresponding event to arrive via long-poll.
func (s *Session) Send(handleID int64, body map[string]any, jsep *JSEP) (*JanusMsg, error) {
	txn := uuid.NewString()

	ch := make(chan *JanusMsg, 1)
	s.mu.Lock()
	s.pending[txn] = ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.pending, txn)
		s.mu.Unlock()
	}()

	resp, err := s.client.SendMessage(s.sessionID, handleID, body, jsep, txn)
	if err != nil {
		return nil, err
	}

	// Janus can respond synchronously (not an "ack") for some operations.
	// If so, use that response directly rather than waiting for long-poll.
	if resp != nil && resp.Janus != "ack" {
		return resp, nil
	}

	select {
	case msg := <-ch:
		return msg, nil
	case <-time.After(30 * time.Second):
		return nil, fmt.Errorf("janus: timeout waiting for transaction %s", txn)
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	}
}

// Events returns a channel of unsolicited events (not matched to a pending txn).
func (s *Session) Events() <-chan *JanusMsg {
	return s.eventsC
}

func (s *Session) Close() {
	s.closeOnce.Do(func() {
		s.cancel()
		if err := s.client.DestroySession(s.sessionID); err != nil {
			s.log.Errorf("destroy session: %v", err)
		}
	})
}

func (s *Session) deliverEvents() {
	for {
		s.mu.Lock()
		var event *JanusMsg
		var out chan *JanusMsg
		if len(s.events) > 0 {
			event, out = s.events[0], s.eventsC
		}
		s.mu.Unlock()
		select {
		case <-s.ctx.Done():
			return
		case <-s.wake:
		case out <- event:
			s.mu.Lock()
			s.events[0] = nil
			s.events = s.events[1:]
			s.mu.Unlock()
		}
	}
}

func (s *Session) loop() {
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-ticker.C:
				if err := s.client.Keepalive(s.sessionID); err != nil {
					s.log.Errorf("keepalive error: %v", err)
				}
			}
		}
	}()

	for {
		if s.ctx.Err() != nil {
			return
		}
		msgs, err := s.client.LongPoll(s.ctx, s.sessionID)
		if err != nil {
			if s.ctx.Err() != nil {
				return
			}
			s.log.Errorf("long poll error: %v", err)
			time.Sleep(time.Second)
			continue
		}
		for _, msg := range msgs {
			s.dispatch(msg)
		}
	}
}

func (s *Session) dispatch(msg *JanusMsg) {
	// Acks are consumed synchronously by SendMessage; ignore them here.
	if msg.Janus == "ack" || msg.Janus == "keepalive" {
		return
	}

	if msg.Transaction != "" {
		s.mu.Lock()
		ch, ok := s.pending[msg.Transaction]
		if ok {
			delete(s.pending, msg.Transaction)
		}
		s.mu.Unlock()

		if ok {
			select {
			case ch <- msg:
			default:
			}
			return
		}
	}

	if s.eventsC == nil {
		return
	}
	s.mu.Lock()
	s.events = append(s.events, msg)
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Session) ID() int64 { return s.sessionID }

func (s *Session) Done() <-chan struct{} { return s.ctx.Done() }
