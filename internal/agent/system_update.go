package agent

import (
	"errors"
	"os"
	"path/filepath"

	"404-probe/internal/protocol"
	"404-probe/internal/systemchecks"
)

type systemUpdateReports struct {
	supported bool
	faultSet  bool
	queued    string
	acked     string
}

func (r *Runner) prepareSystemUpdate(report *protocol.Report) {
	state := &r.systemUpdates
	if !state.faultSet && report.HostHealth != nil && report.HostHealth.Disk.Status == protocol.DiskError {
		marker := filepath.Join(filepath.Dir(r.config.StatePath), systemchecks.SystemUpdateDiskFault)
		file, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			err = file.Close()
		}
		state.faultSet = err == nil || errors.Is(err, os.ErrExist)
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
	request := response.SystemUpdateRequest
	if request == nil || report.SystemUpdate != protocol.SystemUpdateAvailable || state.queued == request.OperationID {
		return
	}
	if err := systemchecks.WriteSystemUpdateRequest(filepath.Dir(r.config.StatePath), *request); err != nil {
		r.logger.Warn("queue system update request", "error", err)
		return
	}
	state.queued = request.OperationID
}
