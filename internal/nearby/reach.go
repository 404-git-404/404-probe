package nearby

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"

	"404-probe/internal/panelproto"
)

// edgeNames are the addresses this program made, and the one they are reached through.
type edgeNames struct {
	agentOrigin string
	names       []string
}

// reach says which names must not be looked up (see panelproto.EdgeTransport).
func (e *Env) reach(state *State) {
	next := &edgeNames{agentOrigin: state.AgentOrigin}
	if parsed, err := url.Parse(state.PanelOrigin); err == nil {
		next.names = append(next.names, parsed.Hostname())
	}
	for _, node := range state.Nodes {
		next.names = append(next.names, node.Host)
	}
	e.edge.Store(next)
}

func (e *Env) through() (string, []string) {
	if known := e.edge.Load(); known != nil {
		return known.agentOrigin, known.names
	}
	return "", nil
}

// unreachable says why a request got no answer. It leaves addresses out: what
// is printed here is often passed on.
func unreachable(err error) string {
	var lookup *net.DNSError
	var certificate *tls.CertificateVerificationError
	var operation *net.OpError
	var slow net.Error
	var request *url.Error
	switch {
	case errors.As(err, &lookup):
		return "解析不到 " + lookup.Name
	case errors.As(err, &certificate):
		return "证书不对：" + certificate.Err.Error()
	case errors.As(err, &slow) && slow.Timeout():
		return "超时没有应答"
	case errors.As(err, &operation) && operation.Err != nil:
		return "连不上：" + operation.Err.Error()
	case errors.As(err, &request):
		return "连不上：" + request.Err.Error()
	}
	return "连不上：" + err.Error()
}

// answered says what came back instead of what was wanted.
func answered(status int, header http.Header) string {
	from := ""
	if header.Get(panelproto.HeaderNode) == "" {
		from = "，不是面板程序答复的"
	}
	return fmt.Sprintf("返回状态码 %d%s", status, from)
}
