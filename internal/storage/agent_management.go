package storage

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"404-probe/internal/protocol"
)

// AgentManagementCapabilities is the current-session capability snapshot used
// to gate destructive and explicit management operations.
type AgentManagementCapabilities struct {
	RemoteUninstall   bool `json:"remote_uninstall"`
	RemoteRemoval     bool `json:"remote_removal"`
	CountryCodeLookup bool `json:"country_code_lookup"`
	Reboot            bool `json:"reboot"`
}

func saveAgentManagementCapabilitiesTx(ctx context.Context, tx *sql.Tx, agentID string, report protocol.Report, received time.Time) error {
	var remoteRemoval, remoteUninstall, countryCodeLookup, reboot int
	if report.Management != nil {
		remoteRemoval = boolInt(report.Management.RemoteRemoval)
		remoteUninstall = boolInt(report.Management.RemoteUninstall)
		countryCodeLookup = boolInt(report.Management.CountryCodeLookup)
		reboot = boolInt(report.Management.Reboot)
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO agent_management_capabilities(
		agent_id,remote_removal,country_code_lookup,epoch,session_id,updated_at,remote_uninstall,reboot
	) VALUES(?,?,?,?,?,?,?,?)
	ON CONFLICT(agent_id) DO UPDATE SET
		remote_removal=excluded.remote_removal,
		remote_uninstall=excluded.remote_uninstall,
		country_code_lookup=excluded.country_code_lookup,
		reboot=excluded.reboot,
		epoch=excluded.epoch,session_id=excluded.session_id,updated_at=excluded.updated_at`,
		agentID, remoteRemoval, countryCodeLookup, int64(report.Epoch), report.SessionID, received.UnixMilli(), remoteUninstall, reboot)
	return err
}

// GetAgentManagementCapabilities returns only a capability row belonging to
// the currently accepted Agent session. Missing or stale rows fail closed.
func (s *Store) GetAgentManagementCapabilities(ctx context.Context, agentID string) (AgentManagementCapabilities, error) {
	var remoteRemoval, remoteUninstall, countryCodeLookup, reboot int
	err := s.db.QueryRowContext(ctx, `SELECT c.remote_removal,c.country_code_lookup,c.remote_uninstall,c.reboot
		FROM agent_management_capabilities c
		JOIN agent_state s ON s.agent_id=c.agent_id AND s.epoch=c.epoch AND s.session_id=c.session_id
		WHERE c.agent_id=?`, agentID).Scan(&remoteRemoval, &countryCodeLookup, &remoteUninstall, &reboot)
	if errors.Is(err, sql.ErrNoRows) {
		return AgentManagementCapabilities{}, nil
	}
	if err != nil {
		return AgentManagementCapabilities{}, err
	}
	return AgentManagementCapabilities{RemoteRemoval: remoteRemoval == 1, RemoteUninstall: remoteUninstall == 1, CountryCodeLookup: countryCodeLookup == 1, Reboot: reboot == 1}, nil
}
