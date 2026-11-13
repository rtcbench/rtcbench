package launch

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rtcbench/rtcbench/internal/core"
	"github.com/rtcbench/rtcbench/pkg/tuning"
)

const baseConfig = `apiVersion: rtcbench/v1
kind: VideoCallStressTest
metadata:
  name: webrtc-tuning
spec:
  plugin: janus
  conference:
    name: room-1234
    usersPerRoom: 2
    joinPolicy:
      concurrency: 2
  network:
    serverIP: 127.0.0.1
  logging:
    console: true
    directory: /tmp/rtcbench-webrtc-tuning-test
`

func load(t *testing.T, webrtc string) (*core.Config, error) {
	t.Helper()
	return LoadConfig([]byte(baseConfig+webrtc), func(string) (string, bool) { return "", false })
}

func TestWebRTCTuningDefaultsWithoutSection(t *testing.T) {
	cfg, err := load(t, "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Spec.WebRTC != tuning.Default() {
		t.Fatalf("defaults not applied: %+v", cfg.Spec.WebRTC)
	}
}

func TestWebRTCTuningMergesOverDefaults(t *testing.T) {
	cfg, err := load(t, `  webrtc:
    pacing:
      factor: 2.5
      burstInterval: 0s
    padding:
      enabled: false
    bandwidthEstimation:
      startBitrateKbps: 300
      aimd:
        nearCapacityRatio: 0
    receiver:
      keyframeRequest:
        stallWait: 1s
`)
	if err != nil {
		t.Fatal(err)
	}
	want := tuning.Default()
	want.Pacing.Factor = 2.5
	want.Pacing.BurstInterval = 0
	want.Padding.Enabled = false
	want.BandwidthEstimation.StartBitrateKbps = 300
	want.BandwidthEstimation.AIMD.NearCapacityRatio = 0
	want.Receiver.KeyframeRequest.StallWait = time.Second
	if cfg.Spec.WebRTC != want {
		t.Fatalf("got %+v\nwant %+v", cfg.Spec.WebRTC, want)
	}
	if got := cfg.Spec.Tuning(); got.Pacing.Factor != 2.5 {
		t.Fatalf("Tuning() = %+v", got.Pacing)
	}
}

func TestWebRTCTuningRejectsUnknownAndInvalidKeys(t *testing.T) {
	for _, tc := range []struct{ section, want string }{
		{"  webrtc:\n    pacing:\n      facter: 2\n", `unknown field "facter"`},
		{"  webrtc:\n    pacing:\n      burstInterval: 40\n", "time.Duration"},
		{"  webrtc:\n    pacing:\n      factor: -1\n", "spec.webrtc.pacing.factor must be greater than 0"},
		{"  webrtc:\n    receiver:\n      keyframeRequest:\n        retryInterval: 0s\n", "spec.webrtc.receiver.keyframeRequest.retryInterval must be a positive duration"},
	} {
		_, err := load(t, tc.section)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: got %v, want %q", tc.section, err, tc.want)
		}
	}
}

func TestSpecTuningFallsBackForCodeConfigs(t *testing.T) {
	var spec core.SpecConfig
	if got := spec.Tuning(); *got != tuning.Default() {
		t.Fatalf("zero spec: %+v", got)
	}
}

func TestWebRTCTuningExampleListsTheDefaults(t *testing.T) {
	data, err := os.ReadFile("../../config-examples/webrtc-tuning.yml")
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"PLUGIN_ID": "janus", "SERVER_IP": "127.0.0.1"}
	cfg, err := LoadConfig(data, func(key string) (string, bool) { v, ok := env[key]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Spec.WebRTC != tuning.Default() {
		t.Fatalf("config-examples/webrtc-tuning.yml no longer matches the defaults:\n%+v", cfg.Spec.WebRTC)
	}
}
