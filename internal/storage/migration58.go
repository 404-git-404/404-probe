package storage

import (
	"context"
	"database/sql"
)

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
	// A registration or pause is not a loss of an online Agent. Include the
	// retained anchor when counting how many Agents were online before a batch.
	if _, err := tx.ExecContext(ctx, `WITH transitions AS MATERIALIZED (
		SELECT e.id,e.agent_id,e.at,e.kind,
			COALESCE(LAG(e.kind) OVER (PARTITION BY e.agent_id ORDER BY e.at,e.id),h.kind,'unknown') AS prior
		FROM agent_presence_events e LEFT JOIN agent_presence_anchor h USING(agent_id)
	), losses AS (
		SELECT id,agent_id,at,at/60000 AS minute FROM transitions WHERE kind='offline' AND prior='online'
	), batches AS (
		SELECT minute,MIN(at) AS first_loss,COUNT(DISTINCT agent_id) AS lost
		FROM losses GROUP BY minute HAVING COUNT(DISTINCT agent_id)>=3
	), deltas AS (
		SELECT at,SUM((kind='online')-(prior='online')) AS delta FROM transitions GROUP BY at
	), online_before AS (
		SELECT at,(SELECT COUNT(*) FROM agent_presence_anchor WHERE kind='online')+
			SUM(delta) OVER (ORDER BY at ROWS UNBOUNDED PRECEDING)-delta AS online
		FROM deltas
	)
	UPDATE agent_presence_events SET reason=?
	WHERE reason IS NULL AND id IN (
		SELECT l.id FROM losses l JOIN batches b USING(minute)
		JOIN online_before o ON o.at=b.first_loss
		WHERE b.lost*5>=o.online*4
	)`, outagePanelStopped); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version,applied_at) VALUES(58,unixepoch()*1000)`)
	return err
}
