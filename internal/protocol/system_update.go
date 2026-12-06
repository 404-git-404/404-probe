package protocol

import (
	"encoding/hex"
	"errors"
	"time"
)

const (
	SystemUpdateAvailable   = "available"
	SystemUpdateNeedsSetup  = "needs_setup"
	SystemUpdateUnsupported = "unsupported"
	MaxUpdatePackages       = 500
	MaxUpgradableNames      = 200
	MaxHeldBackNames        = 20
	SystemUpdateCooldown    = 10 * time.Minute
	MaxUpdateLogBytes       = 64 << 10
	SystemUpdateHeader      = "X-404-Probe-System-Update"
	MaxUpdateReportExtra    = MaxUpdateLogBytes*6 + 56<<10
)

type SystemUpdateRequest struct {
	OperationID string `json:"operation_id"`
	RequestedAt int64  `json:"requested_at"`
}

func (r SystemUpdateRequest) Validate() error {
	if !validSystemUpdateID(r.OperationID) || !validReportTimestamp(r.RequestedAt) {
		return errors.New("invalid system update request")
	}
	return nil
}

func validSystemUpdateID(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

type SystemUpdateResult struct {
	OperationID    string        `json:"operation_id"`
	State          string        `json:"state"`
	ErrorCode      *string       `json:"error_code"`
	StartedAt      *int64        `json:"started_at"`
	FinishedAt     *int64        `json:"finished_at"`
	UpgradedCount  int           `json:"upgraded_count"`
	Packages       []string      `json:"packages"`
	RebootRequired bool          `json:"reboot_required"`
	LogTail        string        `json:"log_tail"`
	PackageCheck   *PackageCheck `json:"package_check,omitempty"`
}

func (r SystemUpdateResult) Validate() error {
	if !validSystemUpdateID(r.OperationID) || r.StartedAt == nil || !validReportTimestamp(*r.StartedAt) ||
		r.UpgradedCount < 0 || len(r.LogTail) > MaxUpdateLogBytes || !validPackageNames(r.Packages, MaxUpdatePackages) {
		return errors.New("invalid system update result")
	}
	switch r.State {
	case "running":
		if r.FinishedAt == nil && r.ErrorCode == nil && r.PackageCheck == nil {
			return nil
		}
	case "skipped":
		if r.FinishedAt != nil && validReportTimestamp(*r.FinishedAt) && *r.FinishedAt >= *r.StartedAt &&
			r.ErrorCode != nil && *r.ErrorCode == "rate_limited" && r.PackageCheck == nil {
			return nil
		}
	case "succeeded", "failed":
		if r.FinishedAt != nil && validReportTimestamp(*r.FinishedAt) && *r.FinishedAt >= *r.StartedAt {
			if r.State == "succeeded" && r.ErrorCode == nil || r.State == "failed" && r.ErrorCode != nil && validUpdateError(*r.ErrorCode) {
				if r.PackageCheck != nil {
					return r.PackageCheck.Validate()
				}
				return nil
			}
		}
	}
	return errors.New("invalid system update state")
}

func validUpdateError(code string) bool {
	switch code {
	case "rate_limited", "disk_fault", "low_space", "agent_upgrading", "apt_update_failed",
		"major_version_change", "dpkg_locked", "upgrade_failed", "timeout":
		return true
	}
	return false
}

func ValidPackageName(name string) bool {
	if len(name) == 0 || len(name) > 64 {
		return false
	}
	for _, c := range name {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '+' && c != '.' && c != ':' {
			return false
		}
	}
	return true
}

func validPackageNames(names []string, limit int) bool {
	if len(names) > limit {
		return false
	}
	for _, name := range names {
		if !ValidPackageName(name) {
			return false
		}
	}
	return true
}
