package storage

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"404-probe/internal/protocol"
)

// Preserve the fleet chart's cells and latest-bucket statistic while reading
// the last ten minutes and queued backfills from their committed minute rows.
// A complete old bucket can still supply the edge of minute retention.
type networkFleetLiveReader struct {
	tx         *sql.Tx
	recentFrom int64
}

type networkFleetLiveKey struct {
	series, at int64
	line       NetworkLine
	target     string
}

type networkFleetLiveBucket struct {
	durable, minute qualityBucketData
}

const networkFleetLiveSelect = `WITH lanes AS MATERIALIZED (
	SELECT s.id,s.target_id,json_extract(t.payload,'$.slot') AS slot,
		json_extract(t.payload,'$.family') AS family,json_extract(t.payload,'$.protocol') AS protocol
	FROM quality_series s JOIN quality_targets t ON t.id=s.target_id
	WHERE s.agent_id=?1 AND s.semantics IN (?2,?3)
	AND (?4='' OR json_extract(t.payload,'$.family')=?4)
	AND (?5='' OR json_extract(t.payload,'$.protocol')=?5)
), minute_ranges AS MATERIALIZED (
	SELECT l.*,MAX(?7,?9) AS first,?8 AS last FROM lanes l WHERE MAX(?7,?9)<?8
	UNION ALL
	SELECT l.*,MAX(?7,d.day_start),MIN(?8,?9,d.day_start+86400000)
	FROM lanes l CROSS JOIN quality_fleet_dirty d ON d.series_id=l.id
	WHERE ?7<MIN(?8,?9) AND d.day_start>?7-86400000 AND d.day_start<MIN(?8,?9)
)
SELECT l.id,l.slot,l.family,l.protocol,l.target_id,b.bucket_start,b.resolution,b.data
FROM lanes l CROSS JOIN quality_buckets b ON b.series_id=l.id
WHERE b.resolution=?6 AND b.bucket_start>=?7 AND b.bucket_start<?8
UNION ALL
SELECT l.id,l.slot,l.family,l.protocol,l.target_id,b.bucket_start,b.resolution,b.data
FROM minute_ranges l CROSS JOIN quality_buckets b ON b.series_id=l.id
WHERE b.resolution=60000 AND b.bucket_start>=l.first AND b.bucket_start<l.last
ORDER BY 6,5,1`

func (r networkFleetLiveReader) scan(ctx context.Context, id string, filter NetworkLine, span networkBucketSpan,
	consume func(NetworkLine, networkFleetBucket)) error {
	width := min(span.resolution, qualityHourMS)
	rows, err := r.tx.QueryContext(ctx, networkFleetLiveSelect, id, protocol.QualityTCPLossSemantics, protocol.QualityStagedSemantics,
		filter.Family, filter.Protocol, width, span.start, span.end, r.recentFrom/width*width)
	if err != nil {
		return err
	}
	parts := make(map[networkFleetLiveKey]networkFleetLiveBucket)
	hasMinutes := false
	for rows.Next() {
		var key networkFleetLiveKey
		var resolution int64
		var wire []byte
		if err := rows.Scan(&key.series, &key.line.Slot, &key.line.Family, &key.line.Protocol, &key.target, &key.at, &resolution, &wire); err != nil {
			rows.Close()
			return err
		}
		b, err := qualityDecodeBucket(wire)
		if err != nil {
			rows.Close()
			return err
		}
		key.at = key.at / width * width
		part := parts[key]
		if resolution == qualityMinuteMS {
			hasMinutes = true
			if part.minute.Histogram == nil {
				part.minute = qualityNewBucket()
			}
			qualityMergeBucket(&part.minute, b)
		} else {
			part.durable = b
		}
		parts[key] = part
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if len(parts) == 0 {
		return nil
	}
	var gaps []protocol.QualityGap
	if hasMinutes {
		gaps, err = readQualityBucketGaps(ctx, r.tx, id, span.start, span.end)
		if err != nil {
			return err
		}
	}
	keys := make([]networkFleetLiveKey, 0, len(parts))
	for key := range parts {
		keys = append(keys, key)
	}
	sortNetworkFleetLiveKeys(keys)
	rollups := map[networkFleetLiveKey]networkFleetBucket{}
	for _, key := range keys {
		part := parts[key]
		bucket := part.durable
		if part.minute.Histogram != nil && part.minute.Stats.Count >= bucket.Stats.Count {
			bucket = part.minute
			setQualityBucketGaps(&bucket, key.at, width, gaps)
		}
		if span.resolution == width {
			out := networkFleetBucket{at: key.at, lastAt: key.at, targetID: key.target, whole: bucket}
			if networkEvening(key.at) {
				out.evening = bucket
			}
			consume(key.line, out)
			continue
		}
		start := key.at / span.resolution * span.resolution
		partition := key
		partition.at = start
		out, exists := rollups[partition]
		if !exists {
			out = networkFleetBucket{at: start, targetID: key.target, whole: qualityNewBucket(), evening: qualityNewBucket()}
		}
		qualityMergeBucket(&out.whole, bucket)
		if networkEvening(key.at) {
			qualityMergeBucket(&out.evening, bucket)
		}
		out.lastAt = key.at
		out.lastWire, err = qualityEncodeBucket(bucket)
		if err != nil {
			return err
		}
		rollups[partition] = out
	}
	keys = keys[:0]
	for key := range rollups {
		keys = append(keys, key)
	}
	sortNetworkFleetLiveKeys(keys)
	for _, key := range keys {
		consume(key.line, rollups[key])
	}
	return nil
}

func sortNetworkFleetLiveKeys(keys []networkFleetLiveKey) {
	slices.SortFunc(keys, func(a, b networkFleetLiveKey) int {
		switch {
		case a.at < b.at:
			return -1
		case a.at > b.at:
			return 1
		case a.target != b.target:
			return strings.Compare(a.target, b.target)
		case a.series < b.series:
			return -1
		case a.series > b.series:
			return 1
		default:
			return 0
		}
	})
}
