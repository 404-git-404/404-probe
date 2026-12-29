package storage

import (
	"context"
	"database/sql"
)

const migration58PanelWindowMS = 60_000

func migrateOutages58Tx(ctx context.Context, tx *sql.Tx) error {
	var applied, hasReason bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=58),
		EXISTS(SELECT 1 FROM pragma_table_info('agent_presence_events') WHERE name='reason')`).Scan(&applied, &hasReason); err != nil || applied {
		return err
	}
	if !hasReason {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE agent_presence_events ADD COLUMN reason TEXT`); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS server_runs (
		id INTEGER PRIMARY KEY,
		started_at INTEGER NOT NULL,
		last_alive_at INTEGER NOT NULL
	)`); err != nil {
		return err
	}
	// Seed the prior Server run from the newest Agent report so the first
	// upgrade downtime over the offline timeout is attributed to the Server.
	if _, err := tx.ExecContext(ctx, `INSERT INTO server_runs(started_at,last_alive_at)
		SELECT MAX(last_seen),MAX(last_seen) FROM agent_state
		WHERE last_seen>0 AND NOT EXISTS(SELECT 1 FROM server_runs)
		HAVING MAX(last_seen) IS NOT NULL`); err != nil {
		return err
	}
	if err := inferHistoricalPanelOutagesTx(ctx, tx); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version,applied_at) VALUES(58,unixepoch()*1000)`)
	return err
}

func inferHistoricalPanelOutagesTx(ctx context.Context, tx *sql.Tx) error {
	state := make(map[string]string)
	online := 0
	anchorRows, err := tx.QueryContext(ctx, `SELECT agent_id,kind FROM agent_presence_anchor`)
	if err != nil {
		return err
	}
	for anchorRows.Next() {
		var id, kind string
		if err := anchorRows.Scan(&id, &kind); err != nil {
			anchorRows.Close()
			return err
		}
		state[id] = kind
		if kind == "online" {
			online++
		}
	}
	if err := anchorRows.Err(); err != nil {
		anchorRows.Close()
		return err
	}
	if err := anchorRows.Close(); err != nil {
		return err
	}

	type historicalLoss struct {
		id           int64
		agentID      string
		at           int64
		onlineBefore int
		hasReason    bool
	}
	var losses []historicalLoss

	eventRows, err := tx.QueryContext(ctx, `SELECT id,agent_id,at,kind,reason IS NOT NULL FROM agent_presence_events ORDER BY at,id`)
	if err != nil {
		return err
	}
	var batchAt int64
	hasBatch := false
	onlineBefore := online
	for eventRows.Next() {
		var id, at int64
		var agentID, kind string
		var hasReason bool
		if err := eventRows.Scan(&id, &agentID, &at, &kind, &hasReason); err != nil {
			eventRows.Close()
			return err
		}
		if !hasBatch || at != batchAt {
			batchAt = at
			hasBatch = true
			onlineBefore = online
		}
		prior := state[agentID]
		if prior == "online" && kind != "online" {
			online--
		} else if prior != "online" && kind == "online" {
			online++
		}
		state[agentID] = kind
		if kind == "offline" && prior == "online" {
			losses = append(losses, historicalLoss{
				id:           id,
				agentID:      agentID,
				at:           at,
				onlineBefore: max(onlineBefore, 1),
				hasReason:    hasReason,
			})
		}
	}
	if err := eventRows.Err(); err != nil {
		eventRows.Close()
		return err
	}
	if err := eventRows.Close(); err != nil {
		return err
	}

	if len(losses) < 3 {
		return nil
	}
	counts := make(map[string]int)
	mark := make([]bool, len(losses))
	markUntil := 0
	for i, j := 0, 0; i < len(losses); i++ {
		for j < len(losses) && losses[j].at-losses[i].at <= migration58PanelWindowMS {
			counts[losses[j].agentID]++
			j++
		}
		distinct := len(counts)
		if distinct >= 3 && distinct*5 >= losses[i].onlineBefore*4 {
			for k := max(i, markUntil); k < j; k++ {
				mark[k] = true
			}
			markUntil = max(markUntil, j)
		}
		if counts[losses[i].agentID] <= 1 {
			delete(counts, losses[i].agentID)
		} else {
			counts[losses[i].agentID]--
		}
	}

	var updateStmt *sql.Stmt
	defer func() {
		if updateStmt != nil {
			_ = updateStmt.Close()
		}
	}()
	for i, loss := range losses {
		if !mark[i] || loss.hasReason {
			continue
		}
		if updateStmt == nil {
			updateStmt, err = tx.PrepareContext(ctx, `UPDATE agent_presence_events SET reason=? WHERE id=? AND reason IS NULL`)
			if err != nil {
				return err
			}
		}
		if _, err := updateStmt.ExecContext(ctx, outagePanelStopped, loss.id); err != nil {
			return err
		}
	}
	return nil
}
