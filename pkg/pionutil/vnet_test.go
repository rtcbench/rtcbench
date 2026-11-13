package pionutil

import (
	"fmt"
	"net"
	"testing"

	"github.com/pion/logging"
	"github.com/pion/transport/v4/vnet"
)

func TestImpairedNetsGetValidAddressesWithTheirProfiles(t *testing.T) {
	router, err := NewImpairmentRouter("127.0.0.1", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer router.Stop()
	_, benchmarking, _ := net.ParseCIDR("198.18.0.0/15")
	ips := map[string]bool{}
	for i := range 400 {
		clientNet, err := buildImpairmentNet(&ImpairmentBinding{Router: router, Profile: &ImpairmentProfile{Name: fmt.Sprint(i)}})
		if err != nil {
			t.Fatalf("net %d: %v", i, err)
		}
		ifc, err := clientNet.InterfaceByName("eth0")
		if err != nil {
			t.Fatal(err)
		}
		addrs, err := ifc.Addrs()
		if err != nil || len(addrs) != 1 {
			t.Fatalf("net %d: addresses %v %v", i, addrs, err)
		}
		ip := addrs[0].(*net.IPNet).IP
		if ip.To4() == nil || !benchmarking.Contains(ip) || ips[ip.String()] {
			t.Fatalf("net %d: address %v", i, ip)
		}
		ips[ip.String()] = true
		if profile := router.proxy.profileForAddr(&net.UDPAddr{IP: ip, Port: 5000}); profile == nil || profile.Name != fmt.Sprint(i) {
			t.Fatalf("net %d at %v: profile %+v", i, ip, profile)
		}
	}
}

func TestVirtualIPsWrapAndSkipTheServer(t *testing.T) {
	router := &ImpairmentRouter{serverIP: "198.18.0.2", proxy: &impairmentProxy{profiles: map[string]*ImpairmentProfile{}}}
	var got []string
	for range 3 {
		got = append(got, router.allocateVirtualIP())
	}
	if fmt.Sprint(got) != "[198.18.0.1 198.18.0.3 198.18.0.4]" {
		t.Fatalf("first addresses %v", got)
	}
	router.nextVirtualIP = virtualIPHosts - 2
	got = got[:0]
	for range 4 {
		got = append(got, router.allocateVirtualIP())
	}
	if fmt.Sprint(got) != "[198.19.255.253 198.19.255.254 198.18.0.1 198.18.0.3]" {
		t.Fatalf("addresses around the wrap %v", got)
	}
	router.proxy.registerProfile("198.18.0.1", &ImpairmentProfile{Name: "old"})
	router.proxy.registerProfile("198.18.0.1", &ImpairmentProfile{Name: "new"})
	if profile := router.proxy.profileForAddr(&net.UDPAddr{IP: net.ParseIP("198.18.0.1")}); profile == nil || profile.Name != "new" {
		t.Fatalf("re-registered address resolves to %+v", profile)
	}
}

func TestBuildParticipantNet(t *testing.T) {
	router, err := vnet.NewRouter(&vnet.RouterConfig{
		Name:          "test",
		CIDR:          "203.0.113.0/24",
		LoggerFactory: logging.NewDefaultLoggerFactory(),
	})
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	defer router.Stop()

	net, err := buildParticipantNet(router, "203.0.113.10")
	if err != nil {
		t.Fatalf("buildParticipantNet: %v", err)
	}
	if net == nil {
		t.Fatal("expected non-nil Net")
	}
}
