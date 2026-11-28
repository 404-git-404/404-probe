package storage

import (
	"fmt"
	"testing"
	"time"

	"404-probe/internal/protocol"
)

func TestSecurityBaselineDashboardReadsStoredSummary(t *testing.T) {
	s, id, _ := testStore(t, ":memory:")
	t.Cleanup(func() { s.Close() })
	ctx := t.Context()
	now := time.Now()
	snapshot := protocol.SecuritySnapshot{SSHKeys: []protocol.SecuritySSHKey{}, Ports: []protocol.SecurityPort{}, UID0: []string{"root"},
		SudoMembers: []protocol.SecuritySudoMember{}, SudoersFiles: []protocol.SecuritySudoersFile{}}
	structure := protocol.SingboxStructure{Outbounds: []protocol.SingboxOutbound{{Tag: "sample", Type: "selector"}}}
	structureDigest, _, err := protocol.InventoryDigest(&structure)
	if err != nil {
		t.Fatal(err)
	}
	seq := uint64(0)
	var digest string
	send := func(full bool, received time.Time) protocol.RootInventoryRequest {
		t.Helper()
		seq++
		var err error
		digest, _, err = protocol.InventoryDigest(&snapshot)
		if err != nil {
			t.Fatal(err)
		}
		baseline := &protocol.SecurityBaselineReport{Status: "ok", CollectedAt: now.UnixMilli(), Digest: digest}
		singbox := &protocol.SingboxStructureReport{Status: "ok", CollectedAt: now.UnixMilli(), Digest: structureDigest}
		if full {
			baseline.Snapshot, singbox.Structure = &snapshot, &structure
		}
		r := validReport(id, 1, "session", "boot", seq, 100+seq, 200+seq)
		r.SystemChecks = &protocol.SystemChecks{Supported: true, SecurityBaseline: baseline, SingboxStructure: singbox}
		state, accepted, reason, err := s.ProcessReport(ctx, id, r, received)
		if err != nil || !accepted {
			t.Fatal(accepted, reason, err)
		}
		return state.RootInventoryRequest
	}
	send(true, now)
	for i := range 25 {
		snapshot.UID0 = append(snapshot.UID0, fmt.Sprintf("test-%02d", i))
	}
	if hint := send(true, now.Add(time.Second)); hint.SecurityBaseline || hint.SingboxStructure {
		t.Fatal(hint)
	}
	detail, err := s.SecurityBaseline(ctx, id)
	if err != nil || detail.ChangeCount != 25 || len(detail.Current.UID0) != 26 {
		t.Fatal(detail, err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE agent_security_baselines SET baseline_json='invalid';
		UPDATE agent_singbox_structures SET structure_json=NULL`); err != nil {
		t.Fatal(err)
	}
	dashboard, err := s.ReadDashboardData(ctx, now, 30*time.Second, false)
	if err != nil || len(dashboard.Records) != 1 {
		t.Fatal(len(dashboard.Records), err)
	}
	summary := dashboard.Records[0].SecurityBaseline
	if summary.Status != "changed" || summary.ChangeCount != 25 || len(summary.Changes) != 20 || summary.SnapshotReceivedAt != now.Add(time.Second).UnixMilli() {
		t.Fatal(summary)
	}
	if hint := send(false, now.Add(time.Minute)); hint.SecurityBaseline || !hint.SingboxStructure {
		t.Fatal(hint)
	}
	if err := s.AcknowledgeSecurityBaseline(ctx, id, digest, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if cleared, err := s.SecurityBaselineSummary(ctx, id); err != nil || cleared.Status != "ok" || cleared.ChangeCount != 0 || len(cleared.Changes) != 0 || cleared.SnapshotReceivedAt != summary.SnapshotReceivedAt {
		t.Fatal(cleared, err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE agent_security_baselines SET snapshot_json=NULL`); err != nil {
		t.Fatal(err)
	}
	if hint := send(false, now.Add(2*time.Minute)); !hint.SecurityBaseline || !hint.SingboxStructure {
		t.Fatal(hint)
	}
	send(true, now.Add(3*time.Minute))
	if hint := send(false, now.Add(4*time.Minute)); hint.SecurityBaseline || hint.SingboxStructure {
		t.Fatal(hint)
	}
}
