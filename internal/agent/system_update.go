package agent

import (
	"errors"
	"os"
	"path/filepath"

	"404-probe/internal/protocol"
	"404-probe/internal/systemchecks"
)

const (
	faultMarkerUnknown int8 = iota
	faultMarkerAbsent
	faultMarkerPresent
)

type systemUpdateReports struct {
	supported   bool
	faultMarker int8
	queued      string
	acked       string
}

func (r *Runner) prepareSystemUpdate(report *protocol.Report) {
	if r.reportIO != nil {
		status := diskStatusUnknown
		if report.HostHealth != nil {
			switch report.HostHealth.Disk.Status {
			case protocol.DiskError:
				status = diskStatusError
			case protocol.DiskOK:
				status = diskStatusOK
			}
		}
		r.reportIO.diskStatus.Store(status)
		if r.systemUpdates.supported {
			if sample := r.reportIO.systemUpdate.Load(); sample != nil {
				report.SystemUpdate = sample.capability
				if sample.result != nil && r.systemUpdates.acked != sample.result.OperationID {
					report.SystemUpdateResult = sample.result
				}
			}
		}
		return
	}
	r.prepareSystemUpdateIO(&r.systemUpdates, report)
}

func (r *Runner) prepareSystemUpdateIO(state *systemUpdateReports, report *protocol.Report) {
	if r.config.StatePath != "" && report.HostHealth != nil {
		marker := filepath.Join(filepath.Dir(r.config.StatePath), systemchecks.SystemUpdateDiskFault)
		switch report.HostHealth.Disk.Status {
		case protocol.DiskError:
			if state.faultMarker != faultMarkerPresent {
				file, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
				if err == nil {
					err = file.Close()
				}
				if err == nil || errors.Is(err, os.ErrExist) {
					state.faultMarker = faultMarkerPresent
				}
			}
		case protocol.DiskOK:
			if state.faultMarker != faultMarkerAbsent {
				err := os.Remove(marker)
				if err == nil || errors.Is(err, os.ErrNotExist) {
					state.faultMarker = faultMarkerAbsent
				}
			}
		}
	}
	if !state.supported {
		return
	}
	report.SystemUpdate = systemchecks.SystemUpdateCapability(r.config.LocalServerAgent)
	result, err := systemchecks.ReadSystemUpdateResult(r.config.LocalServerAgent)
	if err == nil && state.acked != result.OperationID {
		report.SystemUpdateResult = result
	}
}

func (r *Runner) observeSystemUpdate(report protocol.Report, response protocol.ReportResponse) {
	state := &r.systemUpdates
	state.supported = response.Capabilities.SystemUpdate
	if report.SystemUpdateResult != nil && response.SystemUpdateAck == report.SystemUpdateResult.OperationID {
		state.acked = response.SystemUpdateAck
	}
	if r.reportIO != nil {
		input := systemUpdateInput{supported: state.supported, request: response.SystemUpdateRequest}
		select {
		case r.reportIO.updateInput <- input:
		default:
		}
		return
	}
	r.queueSystemUpdate(state, report.SystemUpdate, response.SystemUpdateRequest)
}

func (r *Runner) stripSystemUpdateV190(measurement *protocol.Report) {
	if r.reportSystemUpdateV190 {
		return
	}
	if checks := measurement.SystemChecks; checks != nil {
		checks.Hypervisor = ""
		checks.Packages.LastUpdate = nil
	}
	if result := measurement.SystemUpdateResult; result != nil && result.PackageCheck != nil {
		legacy := *result
		pkg := *result.PackageCheck
		pkg.LastUpdate = nil
		legacy.PackageCheck = &pkg
		measurement.SystemUpdateResult = &legacy
	}
}

func (r *Runner) queueSystemUpdate(state *systemUpdateReports, capability string, request *protocol.SystemUpdateRequest) {
	if request == nil || capability != protocol.SystemUpdateAvailable || state.queued == request.OperationID {
		return
	}
	if err := systemchecks.WriteSystemUpdateRequest(filepath.Dir(r.config.StatePath), *request); err != nil {
		r.logger.Warn("queue system update request", "error", err)
		return
	}
	state.queued = request.OperationID
}
