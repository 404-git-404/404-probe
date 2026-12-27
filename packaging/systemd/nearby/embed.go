// Package nearbysystemd carries the systemd files of the nearby panel.
package nearbysystemd

import _ "embed"

//go:embed 404-probe-panel.service
var PanelUnit string

//go:embed 404-probe-panel-tunnel.service.in
var TunnelUnit string

//go:embed 404-probe-nearby.service
var SyncUnit string

//go:embed 404-probe-nearby.timer
var SyncTimer string

//go:embed server.conf
var ServerDropIn string
