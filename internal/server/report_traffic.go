package server

import (
	"net/http"
	"strings"

	"404-probe/internal/protocol"
)

func offersReportTraffic(r *http.Request) bool {
	return r.Header.Get(protocol.TrafficOfferHeader) == "1" || r.Header.Get(protocol.KnownRevsHeader) != ""
}

func (a *App) trafficReportResponse(r *http.Request, response protocol.ReportResponse, id string, report protocol.Report) protocol.ReportResponse {
	if !offersReportTraffic(r) {
		return response
	}
	response.Capabilities.TrafficV185 = true
	response.Capabilities.SystemUpdateV190 = true
	response.Capabilities.HABackfillV190 = true
	revs := &protocol.ReportRevs{Caps: protocol.ReportBlockRev(response.Capabilities)}
	known := protocol.ParseKnownRevs(r.Header.Get(protocol.KnownRevsHeader))
	if revs.Caps != "" && known.Caps == revs.Caps {
		response.Capabilities = protocol.ReportCapabilities{}
	}
	if response.NetworkQuality != nil {
		revs.Quality = protocol.ReportBlockRev(response.NetworkQuality)
		if revs.Quality != "" && known.Quality == revs.Quality {
			response.NetworkQuality = nil
		}
	}
	if response.SystemCheckSettings != nil {
		revs.Checks = protocol.ReportBlockRev(response.SystemCheckSettings)
		if revs.Checks != "" && known.Checks == revs.Checks {
			response.SystemCheckSettings = nil
		}
	}
	response.Revs = revs
	if !response.Accepted {
		return response
	}
	request := protocol.ClaimRequest{ProtocolVersion: protocol.JobProtocolVersion, AgentEpoch: report.Epoch, SessionID: report.SessionID}
	for value := range strings.SplitSeq(r.Header.Get(protocol.ClaimTypesHeader), ",") {
		request.SupportedProbeTypes = append(request.SupportedProbeTypes, protocol.ProbeType(value))
		if len(request.SupportedProbeTypes) > 6 {
			break
		}
	}
	if request.Validate() != nil {
		request.SupportedProbeTypes = nil
	}
	upgradeProtocol := 0
	switch r.Header.Get(protocol.UpgradeClaimHeader) {
	case "1":
		upgradeProtocol = 1
	case "2":
		upgradeProtocol = 2
	}
	pending, err := a.store.ReportPending(r.Context(), id, report, request.SupportedProbeTypes, upgradeProtocol, a.now())
	if err != nil {
		a.logger.Warn("read pending work after report", "agent_id", id, "error", err)
	} else {
		response.Pending = pending
	}
	return response
}
