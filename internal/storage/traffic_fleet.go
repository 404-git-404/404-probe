package storage

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"sync"
	"time"
)

const (
	// At most this many rate points per device.
	trafficFleetPointLimit = 96
	// Devices read side by side.
	trafficFleetReaders = 4
)

// TrafficSeries is one device's part of the fleet answer. Points and volume
// buckets mean what they mean in TrafficRange; only the rate grid is coarser.
type TrafficSeries struct {
	AgentID            string          `json:"agent_id"`
	First              int64           `json:"first"`
	ResolutionMS       int64           `json:"resolution_ms"`
	Points             []*TrafficPoint `json:"points"`
	VolumeResolutionMS int64           `json:"volume_resolution_ms"`
	VolumeBuckets      []TrafficBucket `json:"volume_buckets"`
}

type TrafficFleet struct {
	Start    int64           `json:"start"`
	End      int64           `json:"end"`
	Now      int64           `json:"now"`
	Machines []TrafficSeries `json:"machines"`
}

type trafficFleetGrid struct {
	start, end, first, res, volumeFirst, volumeRes int64
	count, volumeCount                             int
}

// trafficFleetPlan widens the single-device rate grid by a whole factor until
// it has at most 96 points, so every point is a union of that grid's points.
func trafficFleetPlan(start, end int64, now time.Time) (trafficFleetGrid, error) {
	_, res, count, err := networkStatusGrid(start, end, now)
	if err != nil {
		return trafficFleetGrid{}, err
	}
	g := trafficFleetGrid{start: start, end: end}
	for factor := int64(max(1, (count+trafficFleetPointLimit-1)/trafficFleetPointLimit)); ; factor++ {
		g.res = res * factor
		g.first = start / g.res * g.res
		if g.count = int(ceilDiv64(end-g.first, g.res)); g.count <= trafficFleetPointLimit {
			break
		}
	}
	g.volumeFirst, g.volumeRes, g.volumeCount = trafficVolumeGrid(start, end)
	return g, nil
}

// One indexed scan per device in time order, summed here: sorting and window
// functions in SQL cost several times the scan itself over a month of minutes.
const trafficFleetMeasurements = `SELECT bucket, rx_rate_sum, tx_rate_sum, COALESCE(rate_samples,samples), rx_total, tx_total
	FROM minute_metrics WHERE agent_id=? AND bucket>=? AND bucket<? ORDER BY bucket`

// The columns are declared INTEGER and REAL, so SQLite returns exactly these two types.
func columnInt(v any) int64 {
	if n, ok := v.(int64); ok {
		return n
	}
	f, _ := v.(float64)
	return int64(f)
}

func columnFloat(v any) float64 {
	if f, ok := v.(float64); ok {
		return f
	}
	n, _ := v.(int64)
	return float64(n)
}

// readTrafficSeries follows the counter rules of trafficRangeMeasurements.
func readTrafficSeries(ctx context.Context, query *sql.Stmt, id string, g trafficFleetGrid) (TrafficSeries, error) {
	out := TrafficSeries{AgentID: id, First: g.first, ResolutionMS: g.res, Points: make([]*TrafficPoint, g.count),
		VolumeResolutionMS: g.volumeRes, VolumeBuckets: make([]TrafficBucket, g.volumeCount)}
	for i := range out.VolumeBuckets {
		at := g.volumeFirst + int64(i)*g.volumeRes
		out.VolumeBuckets[i] = TrafficBucket{Start: max(g.start, at), End: min(g.end, at+g.volumeRes)}
	}
	rows, err := query.QueryContext(ctx, id, g.start/qualityMinuteMS*qualityMinuteMS, g.end)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	type rate struct{ rx, tx, samples, rxPeak, txPeak float64 }
	type volume struct {
		down, up     int64
		counted, gap bool
	}
	rates, volumes := make([]rate, g.count), make([]volume, g.volumeCount)
	var bucket, n, rxTotal, txTotal int64
	var rx, tx float64
	// This runs a million times for a month. Scanned into a plain value, a number is
	// handed over as it is; database/sql converts it through text for an int64.
	var raw [6]any
	fields := []any{&raw[0], &raw[1], &raw[2], &raw[3], &raw[4], &raw[5]}
	previous, previousRX, previousTX := int64(math.MinInt64), int64(0), int64(0)
	for rows.Next() {
		if err := rows.Scan(fields...); err != nil {
			return out, err
		}
		bucket, n, rxTotal, txTotal = columnInt(raw[0]), columnInt(raw[3]), columnInt(raw[4]), columnInt(raw[5])
		rx, tx = columnFloat(raw[1]), columnFloat(raw[2])
		if n > 0 {
			r := &rates[(bucket-g.first)/g.res]
			r.rx, r.tx, r.samples = r.rx+rx, r.tx+tx, r.samples+float64(n)
			r.rxPeak, r.txPeak = max(r.rxPeak, rx/float64(n)), max(r.txPeak, tx/float64(n))
		}
		if bucket >= g.start {
			v := &volumes[(bucket-g.volumeFirst)/g.volumeRes]
			v.counted = true
			if previous >= g.start {
				v.down += max(0, rxTotal-previousRX)
				v.up += max(0, txTotal-previousTX)
				if (previous-g.volumeFirst)/g.volumeRes < (bucket-g.volumeFirst)/g.volumeRes && bucket-previous > 300000 {
					v.gap = true
				}
			}
		}
		previous, previousRX, previousTX = bucket, rxTotal, txTotal
	}
	round := func(v float64) int64 { return int64(math.Round(v)) }
	for i, r := range rates {
		if r.samples > 0 {
			out.Points[i] = &TrafficPoint{round(r.rx / r.samples), round(r.tx / r.samples), round(r.rxPeak), round(r.txPeak)}
		}
	}
	for i := range volumes {
		if v := &volumes[i]; v.counted {
			out.VolumeBuckets[i].RXBytes, out.VolumeBuckets[i].TXBytes, out.VolumeBuckets[i].IncludesGap = &v.down, &v.up, v.gap
		}
	}
	return out, rows.Err()
}

// TrafficFleet reads every device's rates and volumes in one answer.
func (s *Store) TrafficFleet(ctx context.Context, start, end int64, now time.Time) (TrafficFleet, error) {
	out := TrafficFleet{Start: start, End: end, Now: now.UnixMilli(), Machines: []TrafficSeries{}}
	grid, err := trafficFleetPlan(start, end, now)
	if err != nil {
		return out, err
	}
	db := s.trafficRangeDB
	if db == nil {
		db = s.db
	}
	rows, err := db.QueryContext(ctx, `SELECT id FROM agents WHERE revoked=0 ORDER BY name COLLATE NOCASE,id`)
	if err != nil {
		return out, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return out, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(ids) == 0 {
		return out, err
	}
	query, err := db.PrepareContext(ctx, trafficFleetMeasurements)
	if err != nil {
		return out, err
	}
	defer query.Close()
	machines := make([]TrafficSeries, len(ids))
	failed := make([]error, len(ids))
	next := make(chan int)
	var workers sync.WaitGroup
	for range trafficFleetReaders {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for i := range next {
				machines[i], failed[i] = readTrafficSeries(ctx, query, ids[i], grid)
			}
		}()
	}
	for i := range ids {
		next <- i
	}
	close(next)
	workers.Wait()
	if err := errors.Join(failed...); err != nil {
		return out, err
	}
	out.Machines = machines
	return out, nil
}
