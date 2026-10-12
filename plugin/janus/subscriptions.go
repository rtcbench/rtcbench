package janus

import (
	"sync"
	"time"

	"github.com/rtcbench/rtcbench/pkg/log"
	janus "github.com/rtcbench/rtcbench/plugin/janus/internal"
)

func watchPublishers(done <-chan struct{}, events <-chan *janus.JanusMsg, handle int64, joined *janus.JanusMsg, negotiate func([]map[string]any) error, logger *log.Logger) error {
	var mu sync.Mutex
	var generation uint64
	wanted, known := map[float64]uint64{}, map[float64]uint64{}
	wake := make(chan struct{}, 1)
	receive := func(msg *janus.JanusMsg) {
		if msg == nil || msg.PluginData == nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		data := msg.PluginData.Data
		for _, key := range []string{"unpublished", "leaving"} {
			if id, ok := data[key].(float64); ok {
				delete(wanted, id)
				delete(known, id)
			}
		}
		publishers, _ := data["publishers"].([]any)
		for _, publisher := range publishers {
			pub, _ := publisher.(map[string]any)
			if id, ok := pub["id"].(float64); ok && wanted[id] == 0 {
				generation++
				wanted[id] = generation
			}
		}
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	receive(joined)
	stopped := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case <-stopped:
				return
			case msg := <-events:
				if msg.Sender == handle {
					receive(msg)
				}
			}
		}
	}()
	update := func() error {
		mu.Lock()
		pending := map[float64]uint64{}
		var streams []map[string]any
		for id, version := range wanted {
			if known[id] != version {
				pending[id] = version
				streams = append(streams, map[string]any{"feed": id})
			}
		}
		mu.Unlock()
		if len(streams) == 0 {
			return nil
		}
		if err := negotiate(streams); err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		for id, version := range pending {
			if wanted[id] == version {
				known[id] = version
			}
		}
		return nil
	}
	if err := update(); err != nil {
		close(stopped)
		return err
	}
	go func() {
		retry := time.NewTimer(time.Hour)
		retry.Stop()
		defer retry.Stop()
		for {
			select {
			case <-done:
				return
			case <-wake:
			case <-retry.C:
			}
			if err := update(); err != nil {
				logger.Errorf("subscribe: %v", err)
				retry.Reset(time.Second)
			}
		}
	}()
	return nil
}
