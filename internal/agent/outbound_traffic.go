package agent

import (
	"context"
	"math"
	"math/bits"
	"net/http"
	"slices"
	"strings"
	"time"

	"404-probe/internal/protocol"
)

type clashConnection struct {
	ID       string   `json:"id"`
	Upload   uint64   `json:"upload"`
	Download uint64   `json:"download"`
	Chains   []string `json:"chains"`
}

type connectionCounters struct {
	up, down uint64
}

type outboundTrafficSampler struct {
	previous map[string]connectionCounters
	at       time.Time
}

func (s *outboundTrafficSampler) sample(at time.Time, connections []clashConnection) []protocol.OutboundEdge {
	type link struct{ from, to string }
	next := make(map[string]connectionCounters, len(connections))
	rates := make(map[link]connectionCounters)
	interval := at.Sub(s.at)
	for _, c := range connections {
		if c.ID == "" {
			continue
		}
		if _, duplicate := next[c.ID]; duplicate {
			continue
		}
		next[c.ID] = connectionCounters{c.Upload, c.Download}
		last, ok := s.previous[c.ID]
		if !ok || interval <= 0 {
			continue
		}
		up, down := byteRate(c.Upload, last.up, interval), byteRate(c.Download, last.down, interval)
		if up == 0 && down == 0 {
			continue
		}
		// Clash lists the exit first. Draw each edge from the group to its member.
		for i := 1; i < len(c.Chains); i++ {
			from, to := c.Chains[i], c.Chains[i-1]
			if from == to || from == "" || to == "" {
				continue
			}
			key := link{from, to}
			total := rates[key]
			rates[key] = connectionCounters{addRate(total.up, up), addRate(total.down, down)}
		}
	}
	s.previous, s.at = next, at

	edges := make([]protocol.OutboundEdge, 0, len(rates))
	for key, rate := range rates {
		edges = append(edges, protocol.OutboundEdge{From: key.from, To: key.to, UpBPS: rate.up, DownBPS: rate.down})
	}
	slices.SortFunc(edges, func(a, b protocol.OutboundEdge) int {
		aTotal, aCarry := bits.Add64(a.UpBPS, a.DownBPS, 0)
		bTotal, bCarry := bits.Add64(b.UpBPS, b.DownBPS, 0)
		if aCarry != bCarry {
			if aCarry > bCarry {
				return -1
			}
			return 1
		}
		if aTotal != bTotal {
			if aTotal > bTotal {
				return -1
			}
			return 1
		}
		if a.From != b.From {
			return strings.Compare(a.From, b.From)
		}
		return strings.Compare(a.To, b.To)
	})
	return edges[:min(len(edges), protocol.MaxOutboundEdges)]
}

func byteRate(current, previous uint64, interval time.Duration) uint64 {
	if current <= previous {
		// A reset or wrap starts a fresh baseline for this counter.
		return 0
	}
	hi, lo := bits.Mul64(current-previous, uint64(time.Second))
	ns := uint64(interval)
	if hi >= ns {
		return math.MaxUint64
	}
	rate, _ := bits.Div64(hi, lo, ns)
	return rate
}

func addRate(a, b uint64) uint64 {
	sum, carry := bits.Add64(a, b, 0)
	if carry != 0 {
		return math.MaxUint64
	}
	return sum
}

func (c clashClient) connections(ctx context.Context) ([]clashConnection, error) {
	var wire struct {
		Connections []clashConnection `json:"connections"`
	}
	_, err := c.getJSON(ctx, "/connections", 16<<20, &wire)
	return wire.Connections, err
}

const clashDelayTimeout = 5 * time.Second

func (c clashClient) outboundDelay(ctx context.Context, name string) (protocol.OutboundDelayResult, bool) {
	ctx, cancel := context.WithTimeout(ctx, clashDelayTimeout)
	defer cancel()
	// The status-report HTTP timeout can be configured independently.
	client := *c.client
	client.Timeout = 0
	c.client = &client
	var wire struct {
		Delay *int `json:"delay"`
	}
	// The destination and timeout belong to the Agent. Escape the complete tag
	// as a single path segment, including any slash or question mark it contains.
	path := clashDelayPath(name)
	status, err := c.getJSON(ctx, path, maxClashResponseBytes, &wire)
	result := protocol.OutboundDelayResult{Name: name}
	if err == nil && wire.Delay != nil && *wire.Delay >= 0 && *wire.Delay <= protocol.MaxOutboundDelayMillis {
		result.DelayMS = wire.Delay
		return result, false
	}
	code := "failed"
	if ctx.Err() == context.DeadlineExceeded || status == http.StatusGatewayTimeout || status == http.StatusRequestTimeout {
		code = "timeout"
	}
	result.Error = &code
	// sing-box uses 503 when the node fails a delay test. The Clash API
	// itself answered, so this status is a per-node failure.
	unavailable := ctx.Err() == nil && (status == 0 || status == http.StatusUnauthorized ||
		status == http.StatusForbidden)
	return result, unavailable
}
