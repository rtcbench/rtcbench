package janus

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/goccy/go-yaml"
	"github.com/rtcbench/rtcbench"
	"github.com/rtcbench/rtcbench/pkg/log"
)

type setupEnv struct {
	rtcbench.PluginEnv
	cfg *rtcbench.Config
}

func TestSetupRoomPublisherLimit(t *testing.T) {
	var decoded map[string]any
	if err := yaml.Unmarshal([]byte("maxPublishers: 30"), &decoded); err != nil {
		t.Fatal(err)
	}
	for _, value := range []any{nil, 30, decoded["maxPublishers"], int64(30), float64(30), 29.5, 10, -1, ^uint64(0), "30"} {
		t.Run(fmt.Sprint(value), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
			}))
			defer srv.Close()
			settings := map[string]any{cfgServerRoot: srv.URL}
			if value != nil {
				settings["maxPublishers"] = value
			}
			cfg := &rtcbench.Config{}
			cfg.Spec.Conference.UsersPerRoom = 15
			cfg.Spec.PluginConfig = map[string]any{PluginID: settings}
			p := &Plugin{}
			err := p.Setup(context.Background(), setupEnv{cfg: cfg})
			valid := value == nil || value == 30 || value == decoded["maxPublishers"] || value == int64(30) || value == float64(30)
			if err == nil || strings.Contains(err.Error(), "maxPublishers") == valid {
				t.Fatalf("limit %v: %v", value, err)
			}
			want := 4096
			if valid && value != nil {
				want = 30
			}
			if valid && p.publishers != want {
				t.Fatalf("limit %v: publishers=%d", value, p.publishers)
			}
		})
	}
}

func (e setupEnv) Config() *rtcbench.Config   { return e.cfg }
func (e setupEnv) LogRegistry() *log.Registry { return log.NewRegistry(nil, nil) }

func TestSetupOptionalHTTPSFlag(t *testing.T) {
	for _, tc := range []struct {
		name        string
		tls         bool
		flag        any
		wantRequest bool
	}{
		{"omitted HTTP", false, nil, true},
		{"omitted HTTPS rejects untrusted certificate", true, nil, false},
		{"explicit false rejects untrusted certificate", true, false, false},
		{"explicit true permits self-signed HTTPS", true, true, true},
		{"invalid flag returns error", false, "true", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requested atomic.Bool
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requested.Store(true)
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
			}))
			if tc.tls {
				srv.StartTLS()
			} else {
				srv.Start()
			}
			defer srv.Close()
			settings := map[string]any{cfgServerRoot: srv.URL}
			if tc.flag != nil {
				settings[cfgAllowInsecure] = tc.flag
			}
			cfg := &rtcbench.Config{}
			cfg.Spec.PluginConfig = map[string]any{PluginID: settings}
			err := (&Plugin{}).Setup(context.Background(), setupEnv{cfg: cfg})
			if err == nil || requested.Load() != tc.wantRequest {
				t.Fatalf("Setup error = %v, request sent = %v, want %v", err, requested.Load(), tc.wantRequest)
			}
		})
	}
}
