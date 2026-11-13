package pionutil

import (
	"fmt"
	"net"
	"time"

	"github.com/pion/transport/v4/vnet"
)

type ImpairmentProfile struct {
	Name         string
	BandwidthBps int
	BurstBytes   int
	QueueLatency time.Duration
	BaseLatency  time.Duration
	JitterStddev time.Duration
	LossPercent  int
	Seed         int64
}

const (
	virtualIPBase  = 198<<24 | 18<<16
	virtualIPHosts = 1<<17 - 2
)

func (r *ImpairmentRouter) allocateVirtualIP() string {
	r.virtualIPMu.Lock()
	defer r.virtualIPMu.Unlock()
	server := net.ParseIP(r.serverIP)
	for {
		n := uint32(virtualIPBase + 1 + r.nextVirtualIP)
		r.nextVirtualIP = (r.nextVirtualIP + 1) % virtualIPHosts
		if ip := net.IPv4(byte(n>>24), byte(n>>16), byte(n>>8), byte(n)); !ip.Equal(server) {
			return ip.String()
		}
	}
}

func buildParticipantNet(router *vnet.Router, virtualIP string) (*vnet.Net, error) {
	net, err := vnet.NewNet(&vnet.NetConfig{StaticIPs: []string{virtualIP}})
	if err != nil {
		return nil, fmt.Errorf("vnet.NewNet: %w", err)
	}

	if err := router.AddNet(net); err != nil {
		return nil, fmt.Errorf("router.AddNet: %w", err)
	}
	return net, nil
}
