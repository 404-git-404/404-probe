package storage

import (
	"bytes"
	"context"
	"database/sql"
	"errors"

	"404-probe/internal/protocol"
)

// The synchronous writer from 9a3f2df. Keep the per-sample arithmetic and
// gap corrections independent of minute materialization.
func referenceQualityEdgeTx(ctx context.Context, tx *sql.Tx, a, b *qualityFact, sign int) error {
	diff, ok := qualityFactPair(a, b)
	if !ok {
		return nil
	}
	{
		var gap bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM quality_gaps g JOIN quality_sessions s ON s.agent_id=g.agent_id WHERE s.id=? AND g.start_at<=? AND g.end_at>=? AND g.reason NOT LIKE 'storage_pruned:%')`, b.Session, b.Time, a.Time).Scan(&gap); err != nil {
			return err
		}
		if gap {
			return nil
		}
	}
	for _, res := range qualityResolutions {
		if a.Time/res != b.Time/res {
			if err := qualityIncomingEdgeTx(ctx, tx, b.Series, res, b.Time, a, b, diff, sign); err != nil {
				return err
			}
			continue
		}
		d := qualityNewBucket()
		d.JitterSum = float64(sign) * diff
		d.Stats.JitterPairs = sign
		if err := qualityBucketUpdateTx(ctx, tx, b.Series, res, b.Time, d); err != nil {
			return err
		}
	}
	return nil
}

func referenceQualityRollupTx(ctx context.Context, tx *sql.Tx, id string, epoch int64, session string, rawID int64, sample protocol.QualitySample, target protocol.QualityTarget, digest []byte, length int) error {
	sem := qualitySampleSemantics(sample)
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO quality_series(agent_id,target_id,semantics) VALUES(?,?,?)`, id, target.ID, sem); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO quality_sessions(agent_id,epoch,session_id) VALUES(?,?,?)`, id, epoch, session); err != nil {
		return err
	}
	var series, sid int64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM quality_series WHERE target_id=? AND semantics=?`, target.ID, sem).Scan(&series); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, `SELECT id FROM quality_sessions WHERE agent_id=? AND epoch=? AND session_id=?`, id, epoch, session).Scan(&sid); err != nil {
		return err
	}
	seq, _ := protocol.QualityInteger(sample.Sequence)
	cfg, _ := protocol.QualityInteger(sample.ConfigRevision)
	slot, _ := protocol.QualityInteger(sample.SlotRevision)
	// Receipt insertion is the single inclusion gate, shared by upload and backfill.
	result, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO quality_receipts VALUES(?,?,?,?,?,?,?,?)`, sid, seq, series, sample.StartedAt, cfg, slot, digest, length)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		var oldHash []byte
		var oldLength int
		if err = tx.QueryRowContext(ctx, `SELECT content_hash,canonical_length FROM quality_receipts WHERE session_key=? AND seq=?`, sid, seq).Scan(&oldHash, &oldLength); err != nil {
			return err
		}
		if !bytes.Equal(oldHash, digest) || oldLength != length {
			return errors.New("quality backfill receipt conflict")
		}
		return nil
	}
	contribution, err := qualityContribution(sample, target.Protocol)
	if err != nil {
		return err
	}
	f := &qualityFact{RawID: rawID, Target: target.ID, Series: series, Session: sid, Seq: seq, Time: sample.StartedAt, Config: cfg, Slot: slot, IP: sample.ResolvedIP, Interval: int64(contribution.IntervalMax)}
	f.Eligible = target.Protocol == "tcp" && sample.Outcome == "success" && sample.Attempt() && sample.LatencyMS != nil
	if f.Eligible {
		f.RTT = sql.NullFloat64{Float64: *sample.LatencyMS, Valid: true}
	}
	prev, err := qualityReadFact(tx.QueryRowContext(ctx, `SELECT `+qualityFactColumns+` FROM quality_facts WHERE target_id=? AND (sample_time,seq)<=(?,?) ORDER BY sample_time DESC,seq DESC,id DESC LIMIT 1`, f.Target, f.Time, f.Seq))
	if err != nil {
		return err
	}
	next, err := qualityReadFact(tx.QueryRowContext(ctx, `SELECT `+qualityFactColumns+` FROM quality_facts WHERE target_id=? AND (sample_time,seq)>(?,?) ORDER BY sample_time,seq,id LIMIT 1`, f.Target, f.Time, f.Seq))
	if err != nil {
		return err
	}
	if err = referenceQualityEdgeTx(ctx, tx, prev, next, -1); err != nil {
		return err
	}
	factResult, err := tx.ExecContext(ctx, `INSERT INTO quality_facts(raw_id,target_id,series_id,session_key,seq,sample_time,config_revision,slot_revision,resolved_ip,eligible,rtt,interval_ms) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, f.RawID, f.Target, f.Series, f.Session, f.Seq, f.Time, f.Config, f.Slot, f.IP, f.Eligible, f.RTT, f.Interval)
	if err != nil {
		return err
	}
	f.ID, err = factResult.LastInsertId()
	if err != nil {
		return err
	}
	contribution.FirstID = f.ID
	contribution.FirstTime = f.Time
	contribution.FirstSeq = f.Seq
	contribution.LastID = f.ID
	contribution.LastTime = f.Time
	contribution.LastSeq = f.Seq
	contribution.ConfigMin = f.Config
	contribution.ConfigMax = f.Config
	contribution.SlotMin = f.Slot
	contribution.SlotMax = f.Slot
	for _, res := range qualityResolutions {
		var gap bool
		start := sample.StartedAt / res * res
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM quality_gaps WHERE agent_id=? AND start_at<? AND (end_at>? OR (start_at=end_at AND start_at>=?)) AND reason NOT LIKE 'storage_pruned:%')`, id, start+res, start, start).Scan(&gap); err != nil {
			return err
		}
		contribution.Gaps = boolInt(gap)
		if err = qualityBucketUpdateTx(ctx, tx, series, res, sample.StartedAt, contribution); err != nil {
			return err
		}
	}
	if err = referenceQualityEdgeTx(ctx, tx, prev, f, 1); err != nil {
		return err
	}
	return referenceQualityEdgeTx(ctx, tx, f, next, 1)
}

// Called before inserting the new gap, so overlapping old gaps cannot subtract
// an edge twice. All corrections and the gap ACK share the upload transaction.
func referenceQualityGapRollupTx(ctx context.Context, tx *sql.Tx, id string, gap protocol.QualityGap) error {
	rows, err := tx.QueryContext(ctx, `SELECT f.id,f.raw_id,f.target_id,f.series_id,f.session_key,f.seq,f.sample_time,f.config_revision,f.slot_revision,f.resolved_ip,f.eligible,f.rtt,f.interval_ms FROM quality_facts f JOIN quality_sessions s ON s.id=f.session_key WHERE s.agent_id=? AND f.sample_time>=? AND f.sample_time<=? ORDER BY f.target_id,f.sample_time,f.seq,f.id`, id, gap.Start-450000, gap.End+450000)
	if err != nil {
		return err
	}
	facts := []*qualityFact{}
	for rows.Next() {
		f, e := qualityReadFact(rows)
		if e != nil {
			rows.Close()
			return e
		}
		facts = append(facts, f)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	oldRows, err := tx.QueryContext(ctx, `SELECT start_at,end_at FROM quality_gaps WHERE agent_id=? AND start_at<=? AND end_at>=? AND reason NOT LIKE 'storage_pruned:%'`, id, gap.End+450000, gap.Start-450000)
	if err != nil {
		return err
	}
	old := [][2]int64{}
	for oldRows.Next() {
		var g [2]int64
		if err = oldRows.Scan(&g[0], &g[1]); err != nil {
			oldRows.Close()
			return err
		}
		old = append(old, g)
	}
	err = oldRows.Err()
	oldRows.Close()
	if err != nil {
		return err
	}
	type key struct{ series, res, t int64 }
	deltas := map[key]qualityBucketData{}
	for i := 1; i < len(facts); i++ {
		a, b := facts[i-1], facts[i]
		diff, ok := qualityFactPair(a, b)
		if !ok || gap.Start > b.Time || gap.End < a.Time {
			continue
		}
		blocked := false
		for _, g := range old {
			if g[0] <= b.Time && g[1] >= a.Time {
				blocked = true
				break
			}
		}
		if blocked {
			continue
		}
		for _, res := range qualityResolutions {
			if a.Time/res != b.Time/res {
				if err = qualityIncomingEdgeTx(ctx, tx, b.Series, res, b.Time, a, b, diff, -1); err != nil {
					return err
				}
				continue
			}
			k := key{b.Series, res, b.Time / res * res}
			d, ok := deltas[k]
			if !ok {
				d = qualityNewBucket()
			}
			d.JitterSum -= diff
			d.Stats.JitterPairs--
			deltas[k] = d
		}
	}
	for k, d := range deltas {
		if err = qualityBucketUpdateTx(ctx, tx, k.series, k.res, k.t, d); err != nil {
			return err
		}
	}
	sr, err := tx.QueryContext(ctx, `SELECT s.id FROM quality_series s WHERE s.agent_id=? AND (EXISTS(SELECT 1 FROM quality_intervals i WHERE i.target_id=s.target_id AND i.start_at<=? AND (i.end_at IS NULL OR i.end_at>=?)) OR EXISTS(SELECT 1 FROM quality_buckets b WHERE b.series_id=s.id AND b.resolution=3600000 AND b.bucket_start<=? AND b.bucket_start+3600000>=?))`, id, gap.End, gap.Start, gap.End, gap.Start)
	if err != nil {
		return err
	}
	ids := []int64{}
	for sr.Next() {
		var sid int64
		if err = sr.Scan(&sid); err != nil {
			sr.Close()
			return err
		}
		ids = append(ids, sid)
	}
	err = sr.Err()
	sr.Close()
	if err != nil {
		return err
	}
	for _, sid := range ids {
		for _, res := range qualityResolutions {
			last := gap.Start / res * res
			if gap.End > gap.Start {
				last = (gap.End - 1) / res * res
			}
			for t := gap.Start / res * res; t <= last; t += res {
				d := qualityNewBucket()
				d.Gaps = 1
				if err = qualityBucketUpdateTx(ctx, tx, sid, res, t, d); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
