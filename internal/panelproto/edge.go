package panelproto

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// EdgeTransport is the default transport, except that the names through gives are
// reached at the addresses of the Agent address and are never looked up.
//
// The panel and backend addresses are made while this program runs. A resolver
// asked for one before it is served remembers "no such name" for as long as the
// zone says (half an hour on Cloudflare). Every proxied name of a zone is
// answered at the same edge addresses, and the Agent address, which the Agents
// use, already resolves. TLS still checks the name that was asked for.
func EdgeTransport(through func() (agentOrigin string, names []string)) *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		agentOrigin, names := through()
		return dialer.DialContext(ctx, network, edgeAddress(address, agentOrigin, names))
	}
	return transport
}

// edgeAddress is where to connect for address: the Agent's host for one of names.
func edgeAddress(address, agentOrigin string, names []string) string {
	host, port, err := net.SplitHostPort(address)
	if err != nil || !slices.ContainsFunc(names, func(name string) bool { return strings.EqualFold(name, host) }) {
		return address
	}
	agent, err := url.Parse(agentOrigin)
	if err != nil || agent.Hostname() == "" {
		return address
	}
	return net.JoinHostPort(agent.Hostname(), port)
}
