package storage

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"404-probe/internal/protocol"
)

func TestOutboundGraphSnapshotRoundTrip(t *testing.T) {
	store, agentID, _ := testStore(t, ":memory:")
	defer store.Close()
	ctx := t.Context()
	now := time.Unix(200, 0)
	zero := 0
	graph := &protocol.OutboundGraph{Nodes: []protocol.OutboundNode{
		{Name: "test-auto", Type: "urltest", Current: "test-b", Choices: []string{"test-b", "test-a"}},
		{Name: "test-a", Type: "vless"}, {Name: "test-b", Type: "direct", DelayMS: &zero},
	}}
	for _, update := range []protocol.OutboundSnapshot{
		{Available: true, Graph: graph},
		{Available: true, GraphOmitted: protocol.OutboundGraphTooMany},
		{Available: false},
	} {
		if err := store.SaveOutboundSnapshot(ctx, agentID, update, now); err != nil {
			t.Fatal(err)
		}
		got, configured, err := store.GetOutboundGraphSnapshot(ctx, agentID)
		if err != nil || !configured || got.Available != update.Available || got.GraphOmitted != update.GraphOmitted || !reflect.DeepEqual(got.Graph, update.Graph) {
			t.Fatalf("round trip = %+v, configured=%t, err=%v", got, configured, err)
		}
		legacy, _, err := store.GetOutboundSnapshot(ctx, agentID)
		if err != nil || legacy.Graph != nil || legacy.GraphOmitted != "" {
			t.Fatalf("selector read = %+v, err=%v", legacy, err)
		}
	}
	for _, oldPayload := range []string{
		`[{"name":"test-select","current":"test-direct","choices":["test-direct"]}]`,
		`{"order_source":"name","selectors":[{"name":"test-select","current":"test-direct","choices":["test-direct"]}]}`,
	} {
		if _, err := store.db.ExecContext(ctx, `UPDATE agent_outbound_snapshots SET available=1, payload_json=? WHERE agent_id=?`, oldPayload, agentID); err != nil {
			t.Fatal(err)
		}
		got, _, err := store.GetOutboundGraphSnapshot(ctx, agentID)
		if err != nil || got.Graph != nil || got.GraphOmitted != "" || len(got.Selectors) != 1 || got.Selectors[0].Name != "test-select" {
			t.Fatalf("legacy read = %+v, err=%v", got, err)
		}
	}
}

func TestOutboundSnapshotLatestSuccessAndUnavailableState(t *testing.T) {
	store, agentID, _ := testStore(t, ":memory:")
	defer store.Close()
	ctx := context.Background()
	first := protocol.OutboundSnapshot{Available: true, OrderSource: "config", Selectors: []protocol.OutboundSelector{{Name: "select", Current: "a", Choices: []string{"a", "b"}}}}
	if err := store.SaveOutboundSnapshot(ctx, agentID, first, time.Unix(200, 0)); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveOutboundSnapshot(ctx, agentID, protocol.OutboundSnapshot{Available: false, Status: protocol.OutboundStatusAuthRequired}, time.Unix(210, 0)); err != nil {
		t.Fatal(err)
	}
	got, configured, err := store.GetOutboundSnapshot(ctx, agentID)
	if err != nil || !configured || got.Available || got.Status != protocol.OutboundStatusAuthRequired || got.OrderSource != "config" || got.CheckedAt != time.Unix(210, 0).UnixMilli() || got.UpdatedAt == nil || *got.UpdatedAt != time.Unix(200, 0).UnixMilli() || len(got.Selectors) != 1 {
		t.Fatalf("snapshot=%+v configured=%t err=%v", got, configured, err)
	}
	replacement := protocol.OutboundSnapshot{Available: true, Selectors: []protocol.OutboundSelector{{Name: "other", Current: "x", Choices: []string{"x"}}}}
	if err := store.SaveOutboundSnapshot(ctx, agentID, replacement, time.Unix(220, 0)); err != nil {
		t.Fatal(err)
	}
	got, _, _ = store.GetOutboundSnapshot(ctx, agentID)
	if len(got.Selectors) != 1 || got.Selectors[0].Name != "other" {
		t.Fatalf("snapshot was not replaced: %+v", got)
	}
}

func TestOutboundSnapshotHonorsAgentState(t *testing.T) {
	store, agentID, _ := testStore(t, ":memory:")
	defer store.Close()
	ctx := context.Background()
	value := protocol.OutboundSnapshot{Available: false}
	if err := store.SaveOutboundSnapshot(ctx, "missing", value, time.Now()); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("missing error=%v", err)
	}
	if changed, err := store.DisableAgent(ctx, agentID, time.Now()); err != nil || !changed {
		t.Fatalf("disable=%t err=%v", changed, err)
	}
	if err := store.SaveOutboundSnapshot(ctx, agentID, value, time.Now()); !errors.Is(err, ErrAgentDisabled) {
		t.Fatalf("disabled error=%v", err)
	}
}
