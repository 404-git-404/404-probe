package agent

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"time"
)

// System resolution may read /etc/resolv.conf, /etc/hosts or NSS files.
// Carry the last successful answers across connection pool resets.
type serverDNS struct {
	mu     sync.Mutex
	hosts  map[string]*serverDNSHost
	lookup func(context.Context, string, string) ([]netip.Addr, error)
}

type serverDNSHost struct {
	addresses []netip.Addr
	next      time.Time
	done      chan struct{}
	err       error
}

func (dns *serverDNS) resolve(ctx context.Context, name string) ([]netip.Addr, error) {
	dns.mu.Lock()
	host := dns.hosts[name]
	if host == nil {
		host = &serverDNSHost{}
		dns.hosts[name] = host
	}
	if host.done == nil && !time.Now().Before(host.next) {
		host.done = make(chan struct{})
		go dns.refresh(name, host)
	}
	addresses, done, err := host.addresses, host.done, host.err
	dns.mu.Unlock()
	if len(addresses) != 0 || done == nil {
		return addresses, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-done:
		dns.mu.Lock()
		defer dns.mu.Unlock()
		return host.addresses, host.err
	}
}

func (dns *serverDNS) refresh(name string, host *serverDNSHost) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	addresses, err := dns.lookup(ctx, "ip", name)
	dns.mu.Lock()
	defer dns.mu.Unlock()
	if err == nil && len(addresses) > 0 {
		host.addresses = addresses
		host.err = nil
		host.next = time.Now().Add(time.Minute)
	} else {
		if len(host.addresses) == 0 {
			host.err = err
			if host.err == nil {
				host.err = errors.New("Server name has no IP addresses")
			}
		}
		host.next = time.Now().Add(10 * time.Second)
	}
	close(host.done)
	host.done = nil
}

func (dns *serverDNS) dial(ctx context.Context, dial func(context.Context, string, string) (net.Conn, error), network, address string) (net.Conn, error) {
	name, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	if _, err := netip.ParseAddr(name); err == nil {
		return dial(ctx, network, address)
	}
	addresses, err := dns.resolve(ctx, name)
	if err != nil {
		return nil, err
	}
	// Interleave families before timed fallback so broken IPv6 does not
	// postpone IPv4 behind every AAAA answer (and vice versa).
	var first, other []netip.Addr
	for _, ip := range addresses {
		if ip.Is4() == addresses[0].Is4() {
			first = append(first, ip)
		} else {
			other = append(other, ip)
		}
	}
	if len(other) == 0 && len(first) == 1 {
		return dial(ctx, network, net.JoinHostPort(first[0].String(), port))
	}
	type result struct {
		conn net.Conn
		err  error
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan result)
	launch := func(ip netip.Addr) {
		go func() {
			conn, err := dial(ctx, network, net.JoinHostPort(ip.String(), port))
			select {
			case results <- result{conn, err}:
			case <-ctx.Done():
				if conn != nil {
					_ = conn.Close()
				}
			}
		}()
	}
	pending := 0
	startNext := func() {
		if len(first) == 0 {
			first, other = other, first
		}
		if len(first) > 0 {
			launch(first[0])
			first = first[1:]
			pending++
		}
		first, other = other, first
	}
	startNext()
	timer := time.NewTimer(300 * time.Millisecond)
	defer timer.Stop()
	for pending != 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case result := <-results:
			if result.err == nil {
				return result.conn, nil
			}
			err = result.err
			pending--
			if pending == 0 && (len(first)+len(other) > 0) {
				startNext()
			}
		case <-timer.C:
			startNext()
			if len(first)+len(other) > 0 {
				timer.Reset(300 * time.Millisecond)
			}
		}
	}
	return nil, err
}
