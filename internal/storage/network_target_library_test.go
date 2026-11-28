package storage

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"404-probe/internal/auth"
	"404-probe/internal/protocol"
)

func TestNetworkTargetMutationsRollBackAllAgents(t *testing.T) {
	first := newV4Kit(t)
	s, ctx := first.s, first.ctx
	second := strings.Repeat("b", 32)
	if err := s.AddAgent(ctx, second, "zz-last-agent", auth.Hash(second), first.now); err != nil {
		t.Fatal(err)
	}
	fields := NetworkTargetFields{Region: "Asia", ISP: "ISP", Host: "example.com", Port: 443}
	target, err := s.CreateNetworkTarget(ctx, fields)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{first.id, second}
	if out, err := s.ApplyNetworkTarget(ctx, target.ID, ids, first.tick()); err != nil || len(out.Added) != 2 {
		t.Fatal(out, err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE quality_config SET settings_revision=? WHERE agent_id=?`, int64(math.MaxInt64), second); err != nil {
		t.Fatal(err)
	}
	old := first.get()
	now := first.now.Add(time.Minute)
	fields.Host = "1.1.1.1"
	if _, err := s.UpdateNetworkTarget(ctx, target.ID, target.Revision, fields, now); !errors.Is(err, ErrQualityInvalid) {
		t.Fatal("update", err)
	}
	if _, err := s.DeleteNetworkTarget(ctx, target.ID, target.Revision, now); !errors.Is(err, ErrQualityInvalid) {
		t.Fatal("delete", err)
	}
	other, err := s.CreateNetworkTarget(ctx, fields)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApplyNetworkTarget(ctx, other.ID, ids, now); !errors.Is(err, ErrQualityInvalid) {
		t.Fatal("apply", err)
	}
	got := first.get()
	if got.SettingsRevision != old.SettingsRevision || got.ConfigRevision != old.ConfigRevision ||
		len(got.Slots) != 1 || got.Slots[0] != old.Slots[0] {
		t.Fatal("first Agent changed", got)
	}
	targets, err := s.ListNetworkTargets(ctx)
	if err != nil || len(targets) != 2 || targets[0].ID != other.ID || len(targets[0].UsedBy) != 0 ||
		targets[1].ID != target.ID || targets[1].Revision != target.Revision || targets[1].Host != target.Host || len(targets[1].UsedBy) != 2 {
		t.Fatal(targets, err)
	}
}

func TestNetworkTargetLegacyLabelsAndImplicitDelete(t *testing.T) {
	k := v4Base(t, false)
	s, ctx := k.s, k.ctx
	var id string
	if err := s.db.QueryRowContext(ctx, `SELECT library_id FROM quality_slot_settings WHERE agent_id=? AND slot='telecom'`, k.id).Scan(&id); err != nil {
		t.Fatal(err)
	}
	markLegacy := func() {
		if _, err := s.db.ExecContext(ctx, `UPDATE quality_slot_settings SET legacy_label=1 WHERE agent_id=? AND slot='telecom'`, k.id); err != nil {
			t.Fatal(err)
		}
	}
	assertLabel := func(want int) {
		t.Helper()
		if got := k.count(`SELECT legacy_label FROM quality_slot_settings WHERE agent_id=? AND slot='telecom'`, k.id); got != want {
			t.Fatalf("legacy_label=%d want %d", got, want)
		}
	}
	markLegacy()
	assertLabel(1)
	fields := NetworkTargetFields{Region: "new-region", ISP: k.get().Slots[0].ISP, Host: "example.com", Port: 443}
	if _, err := s.UpdateNetworkTarget(ctx, id, 1, fields, k.tick()); err != nil {
		t.Fatal(err)
	}
	assertLabel(0)
	markLegacy()
	fields.Region = "other-region"
	other, err := s.CreateNetworkTarget(ctx, fields)
	if err != nil {
		t.Fatal(err)
	}
	cfg := k.get()
	cfg.Slots[0].LibraryID = other.ID
	if _, err := s.SaveQualityConfigV4(ctx, k.id, protocol.QualityV4SaveRequest{ExpectedRevision: cfg.SettingsRevision, IntervalMS: cfg.IntervalMS, Slots: cfg.Slots}, k.tick()); err != nil {
		t.Fatal(err)
	}
	assertLabel(0)
	if got := len(k.get().Slots); got != 3 {
		t.Fatalf("implicit layout already replaced: %d", got)
	}
	if out, err := s.DeleteNetworkTarget(ctx, other.ID, other.Revision, k.tick()); err != nil || len(out.Removed) != 1 {
		t.Fatal(out, err)
	}
	if got := k.get(); len(got.Slots) != 0 {
		t.Fatal("deleted target left implicit placeholders", got.Slots)
	}
}

func TestNetworkTargetMutationsSkipIneligibleAgents(t *testing.T) {
	k := newV4Kit(t)
	s, ctx := k.s, k.ctx
	fields := NetworkTargetFields{Region: "region", ISP: "ISP", Host: "example.com", Port: 443}
	target, err := s.CreateNetworkTarget(ctx, fields)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{k.id}
	reasons := map[string]string{}
	for i, reason := range []string{"revoked", "removing", "unsupported", ""} {
		id := strings.Repeat(string(rune('b'+i)), 32)
		if err := s.AddAgent(ctx, id, "fixture-"+id[:1], auth.Hash(id), k.now); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		if reason != "" {
			reasons[id] = reason
		}
	}
	if out, err := s.ApplyNetworkTarget(ctx, target.ID, ids, k.tick()); err != nil || len(out.Added) != len(ids) {
		t.Fatal(out, err)
	}
	before := make(map[string]protocol.QualityV4Config)
	for _, id := range ids {
		before[id], err = s.GetQualityConfigV4(ctx, id, k.now)
		if err != nil {
			t.Fatal(err)
		}
	}
	unsupported := v4Caps(protocol.QualityIPv6None)
	unsupported.ExcludedReason = "platform_excluded:alpine"
	for i := range unsupported.Lanes {
		unsupported.Lanes[i].Supported, unsupported.Lanes[i].Reason = false, "platform_excluded"
	}
	report := validReport(ids[3], 1, "test", "boot", 1, 10, 20)
	report.OS, report.NetworkQualityV2 = "alpine", unsupported
	if _, accepted, why, err := s.ProcessReport(ctx, ids[3], report, k.tick()); err != nil || !accepted {
		t.Fatal(accepted, why, err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE agents SET revoked=1 WHERE id=?1;
		INSERT INTO agent_removal_operations(operation_id,agent_id,status,requested_epoch,requested_session_id,active_epoch,active_session_id,created_at,updated_at)
		VALUES(?2,?2,'requested',1,'test',1,'test',1,1);
		UPDATE agents SET disabled_at=1 WHERE id=?3`, ids[1], ids[2], ids[4]); err != nil {
		t.Fatal(err)
	}
	assertSkipped := func(skipped []NetworkTargetSkippedAgent) {
		t.Helper()
		if len(skipped) != len(reasons) {
			t.Fatal(skipped)
		}
		for _, skipped := range skipped {
			if reasons[skipped.ID] != skipped.Reason || skipped.Name != "fixture-"+skipped.ID[:1] {
				t.Fatal(skipped)
			}
		}
	}
	fields.Region = "updated"
	updated, err := s.UpdateNetworkTarget(ctx, target.ID, 1, fields, k.tick())
	if err != nil || updated.UpdatedAgents != 2 {
		t.Fatal(updated, err)
	}
	assertSkipped(updated.Skipped)
	paused, err := s.GetQualityConfigV4(ctx, ids[4], k.now)
	if err != nil || len(paused.Slots) != 1 || paused.Slots[0].Region != fields.Region {
		t.Fatal(paused, err)
	}
	deleted, err := s.DeleteNetworkTarget(ctx, target.ID, 2, k.tick())
	if err != nil || len(deleted.Removed) != 2 {
		t.Fatal(deleted, err)
	}
	assertSkipped(deleted.Skipped)
	if listed, err := s.ListNetworkTargets(ctx); err != nil || len(listed) != 0 {
		t.Fatal(listed, err)
	}
	for id := range reasons {
		got, err := s.GetQualityConfigV4(ctx, id, k.now)
		if err != nil || got.SettingsRevision != before[id].SettingsRevision || len(got.Slots) != 1 || got.Slots[0] != before[id].Slots[0] {
			t.Fatal(id, got, err)
		}
	}
	paused, err = s.GetQualityConfigV4(ctx, ids[4], k.now)
	if err != nil || len(paused.Slots) != 0 {
		t.Fatal(paused, err)
	}
	newTarget, err := s.CreateNetworkTarget(ctx, fields)
	if err != nil || newTarget.ID == target.ID {
		t.Fatal(newTarget, err)
	}
	out, err := s.ApplyNetworkTarget(ctx, newTarget.ID, ids, k.tick())
	if err != nil || len(out.Added) != 2 || out.Added[0] != k.id || out.Added[1] != ids[4] || len(out.Skipped) != len(reasons) {
		t.Fatal(out, err)
	}
	for _, skipped := range out.Skipped {
		if reasons[skipped.AgentID] != skipped.Reason {
			t.Fatal(skipped)
		}
	}
}

func TestNetworkTargetLibraryUpdatesPausedAgent(t *testing.T) {
	k := newV4Kit(t)
	s, ctx := k.s, k.ctx
	fields := NetworkTargetFields{Region: "region", ISP: "ISP", Host: "example.com", Port: 443}
	target, err := s.CreateNetworkTarget(ctx, fields)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE agents SET disabled_at=? WHERE id=?`, k.now.UnixMilli(), k.id); err != nil {
		t.Fatal(err)
	}
	applied, err := s.ApplyNetworkTarget(ctx, target.ID, []string{k.id}, k.tick())
	if err != nil || len(applied.Added) != 1 || len(applied.Skipped) != 0 {
		t.Fatal(applied, err)
	}
	fields.Region = "updated"
	updated, err := s.UpdateNetworkTarget(ctx, target.ID, target.Revision, fields, k.tick())
	if err != nil || updated.UpdatedAgents != 1 || len(updated.Skipped) != 0 || k.get().Slots[0].Region != fields.Region {
		t.Fatal(updated, err)
	}
	deleted, err := s.DeleteNetworkTarget(ctx, target.ID, updated.Target.Revision, k.tick())
	if err != nil || len(deleted.Removed) != 1 || len(deleted.Skipped) != 0 || len(k.get().Slots) != 0 {
		t.Fatal(deleted, err)
	}
}

func TestNetworkTargetLibraryRetiredReferenceCanBeEditedAndRemoved(t *testing.T) {
	k := newV4Kit(t)
	s, ctx := k.s, k.ctx
	fields := NetworkTargetFields{Region: "region", ISP: "ISP", Host: "example.com", Port: 443}
	target, err := s.CreateNetworkTarget(ctx, fields)
	if err != nil {
		t.Fatal(err)
	}
	other := strings.Repeat("c", 32)
	if err := s.AddAgent(ctx, other, "device without reference", auth.Hash(other), k.now); err != nil {
		t.Fatal(err)
	}
	if out, err := s.ApplyNetworkTarget(ctx, target.ID, []string{k.id, other}, k.tick()); err != nil || len(out.Added) != 2 {
		t.Fatal(out, err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO agent_removal_operations(operation_id,agent_id,status,requested_epoch,requested_session_id,active_epoch,active_session_id,created_at,updated_at)
		VALUES(?1,?1,'requested',1,'test',1,'test',1,1)`, k.id); err != nil {
		t.Fatal(err)
	}
	if out, err := s.DeleteNetworkTarget(ctx, target.ID, target.Revision, k.tick()); err != nil || len(out.Skipped) != 1 || out.Skipped[0].ID != k.id {
		t.Fatal(out, err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM agent_removal_operations WHERE agent_id=?`, k.id); err != nil {
		t.Fatal(err)
	}
	cfg := k.get()
	if len(cfg.Slots) != 1 || cfg.Slots[0].LibraryID != target.ID || cfg.Slots[0].Host != fields.Host {
		t.Fatal(cfg.Slots)
	}
	cfg.Slots[0].IPv4ICMP = false
	cfg.Slots[0].Host = "ignore-request-value.test"
	saved, err := s.SaveQualityConfigV4(ctx, k.id, protocol.QualityV4SaveRequest{ExpectedRevision: cfg.SettingsRevision,
		IntervalMS: cfg.IntervalMS, Slots: cfg.Slots, Objects: true}, k.tick())
	if err != nil || len(saved.Slots) != 1 || saved.Slots[0].IPv4ICMP || saved.Slots[0].Host != fields.Host {
		t.Fatal(saved, err)
	}
	otherConfig, err := s.GetQualityConfigV4(ctx, other, k.now)
	if err != nil {
		t.Fatal(err)
	}
	copyOfRetired := saved.Slots[0]
	copyOfRetired.Slot = "new-1"
	_, err = s.SaveQualityConfigV4(ctx, other, protocol.QualityV4SaveRequest{ExpectedRevision: otherConfig.SettingsRevision,
		IntervalMS: otherConfig.IntervalMS, Slots: []protocol.QualityV4Slot{copyOfRetired}, Objects: true}, k.tick())
	var fieldErrors *QualityLibraryFieldErrors
	if !errors.As(err, &fieldErrors) || len(fieldErrors.Details) != 1 || fieldErrors.Details[0].Code != "library_not_found" {
		t.Fatal(err)
	}
	var last NetworkTarget
	for i := range networkTargetLimit {
		fields.Host = fmt.Sprintf("target-%d.example.com", i)
		last, err = s.CreateNetworkTarget(ctx, fields)
		if err != nil {
			t.Fatalf("active target %d: %v", i+1, err)
		}
	}
	listed, err := s.ListNetworkTargets(ctx)
	if err != nil || len(listed) != networkTargetLimit {
		t.Fatal(len(listed), err)
	}
	for _, row := range listed {
		if row.ID == target.ID {
			t.Fatal("retired target visible in library")
		}
	}
	removed, err := s.SaveQualityConfigV4(ctx, k.id, protocol.QualityV4SaveRequest{ExpectedRevision: saved.SettingsRevision,
		IntervalMS: saved.IntervalMS, Slots: []protocol.QualityV4Slot{}, Objects: true}, k.tick())
	if err != nil || len(removed.Slots) != 0 {
		t.Fatal(removed, err)
	}
	if _, err := s.DeleteNetworkTarget(ctx, last.ID, last.Revision, k.tick()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateNetworkTarget(ctx, fields); err != nil {
		t.Fatal(err)
	}
	if n := k.count(`SELECT count(*) FROM network_target_library WHERE id=?`, target.ID); n != 0 {
		t.Fatalf("unreferenced retired target still exists: %d", n)
	}
}
