// Package hasystemd carries the systemd files that ha init and ha join install.
package hasystemd

import _ "embed"

//go:embed 404-probe-ha.service.in
var DaemonUnit string

//go:embed server.conf
var ServerDropIn string

//go:embed cloudflared.conf.in
var TunnelDropIn string
