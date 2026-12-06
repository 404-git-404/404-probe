package agent

import (
	"context"
	"net/netip"
	"testing"
	"time"
)

func TestServerDNSUsesCachedAddressesDuringBlockedRefresh(t *testing.T) {
	ip := netip.MustParseAddr("192.0.2.10")
	release := make(chan struct{})
	defer close(release)
	dns := &serverDNS{
		hosts: map[string]*serverDNSHost{"stub.invalid": {addresses: []netip.Addr{ip}}},
		lookup: func(context.Context, string, string) ([]netip.Addr, error) {
			<-release
			return []netip.Addr{ip}, nil
		},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	addrs, err := dns.resolve(ctx, "stub.invalid")
	if err != nil || len(addrs) != 1 || addrs[0] != ip {
		t.Fatalf("cached DNS addresses = %v, error = %v", addrs, err)
	}
}
