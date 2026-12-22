package agent

import (
	"404-probe/internal/protocol"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
)

var errQualityAuthorization = errors.New("quality session unavailable")

type qualityHTTPStatusError struct {
	status int
	code   string
	auth   bool
	msg    string
}

func (e qualityHTTPStatusError) Error() string { return e.msg }
func (e qualityHTTPStatusError) Unwrap() error {
	if e.auth {
		return errQualityAuthorization
	}
	return nil
}

type qualityControl struct {
	excludedReason        string // Local platform gate, immutable for this Runner.
	mu                    sync.Mutex
	wake                  chan struct{}
	allowed, fetch        bool
	config                *protocol.QualityConfig
	generation            uint64
	stopSerial            uint64       // A stop fence cannot be coalesced away by a later resume.
	sequence              int64        // Survives local worker restart in this Runner/session.
	retained              []qualityRow // Acknowledged rows preserved across temporary 401 auth recovery.
	retainedBytes         int
	wallRollbackAt        time.Time
	hasWallRollback       bool
	backfillSerial        uint64
	backfillConsumed      uint64
	backfillExternal      bool
	backfillHasSince      bool
	backfillSince         int64
	replayPendingActive   bool
	replayPendingMinSeq   int64
	replayPendingFailures int
	replayResetSerial     uint64
	now                   func() time.Time // Instance-local test clock; production keeps monotonic time.Now.
	random                func() float64
	probe                 qualityProbeFunc
	uploadScheduled       func(time.Time) // Instance-local deterministic timing observation.
	scheduleObserved      func(uint64, int)
	sampleQueued          func(string, string)
	// userTargets is true while the Server answered the targets header of this session: user-entered
	// targets are accepted, and catalog targets are not (guarded by mu).
	userTargets bool
	ipv6        *qualityIPv6Monitor
	// NAT64 discovery starts once, when the first user target is installed; the fields let tests
	// inject the resolver and the clock.
	nat64Ctx      context.Context // the context of the running discovery loop
	nat64Done     bool            // the first discovery completed or timed out in this process
	nat64Timer    *time.Timer
	nat64Timeout  time.Duration
	nat64Resolver nat64Lookup
	nat64Wait     func(time.Duration) <-chan time.Time
}

func newQualityControl() *qualityControl {
	return &qualityControl{wake: make(chan struct{}, 1), ipv6: newQualityIPv6Monitor()}
}
func (q *qualityControl) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}
func (r *Runner) stopQuality(reason string) {
	if r.quality == nil {
		return
	}
	q := r.quality
	q.mu.Lock()
	q.allowed = false
	q.fetch = false
	q.config = nil
	q.generation++
	q.stopSerial++
	q.retained = nil
	q.retainedBytes = 0
	q.backfillConsumed = q.backfillSerial
	q.backfillExternal = false
	q.backfillHasSince = false
	q.backfillSince = 0
	q.replayPendingActive = false
	q.replayPendingMinSeq = 0
	q.replayPendingFailures = 0
	q.replayResetSerial++
	q.mu.Unlock()
	q.signal()
	r.logger.Info("quality stopped", "reason", reason)
}
func (r *Runner) clearQualityBackfillPending() {
	if r.quality == nil {
		return
	}
	q := r.quality
	q.mu.Lock()
	if !q.replayPendingActive && q.backfillConsumed == q.backfillSerial {
		q.mu.Unlock()
		return
	}
	q.backfillConsumed = q.backfillSerial
	q.backfillExternal = false
	q.backfillHasSince = false
	q.backfillSince = 0
	q.replayPendingActive = false
	q.replayPendingMinSeq = 0
	q.replayPendingFailures = 0
	q.replayResetSerial++
	q.mu.Unlock()
	q.signal()
}
func (r *Runner) triggerQualityBackfill(lastCollectedAt int64) {
	if r.quality == nil {
		return
	}
	q := r.quality
	q.mu.Lock()
	pending := q.backfillSerial != q.backfillConsumed
	if !pending || !q.backfillExternal {
		q.backfillExternal = true
		q.backfillHasSince = lastCollectedAt > 0
		q.backfillSince = max(int64(0), lastCollectedAt)
	} else if lastCollectedAt <= 0 {
		q.backfillHasSince = false
		q.backfillSince = 0
	} else if q.backfillHasSince && lastCollectedAt < q.backfillSince {
		q.backfillSince = lastCollectedAt
	}
	q.backfillSerial++
	q.mu.Unlock()
	q.signal()
}
func (r *Runner) triggerQualityBackfillRetry() {
	if r.quality == nil {
		return
	}
	q := r.quality
	q.mu.Lock()
	if !q.replayPendingActive {
		q.mu.Unlock()
		return
	}
	pending := q.backfillSerial != q.backfillConsumed
	if !pending {
		q.backfillExternal = false
		q.backfillHasSince = false
		q.backfillSince = 0
		q.backfillSerial++
	}
	q.mu.Unlock()
	q.signal()
}
func qualityValidateConfig(c protocol.QualityConfig) error { return qualityValidateConfigFor(c, false) }

// qualityValidateConfigFor validates a configuration. userTargets is whether this session negotiated
// user-entered targets: then active targets must be source "user" and pass the host rules shared with
// the Server; otherwise they must be catalog targets as before.
func qualityValidateConfigFor(c protocol.QualityConfig, userTargets bool) error {
	limit := 6
	if c.Version == 2 {
		limit = 12
		if userTargets {
			limit = 4 * protocol.QualityMaxObjects
		}
		if c.Capabilities != nil && c.Capabilities.Validate() != nil {
			return errors.New("invalid quality capability details")
		}
		if c.Semantics != protocol.QualityV2Semantics && c.Semantics != protocol.QualityStagedSemantics {
			return errors.New("unsupported quality semantics")
		}
	}
	intervalValid := c.IntervalMS == 30000 || c.Version == 2 && c.Semantics == protocol.QualityStagedSemantics && c.IntervalMS >= 30000 && c.IntervalMS <= 300000 && c.IntervalMS%30000 == 0
	if (c.Version != 1 && c.Version != 2) || !intervalValid || c.JitterPercent != 20 || c.TimeoutMS != 5000 || len(c.Targets) > limit {
		return errors.New("invalid quality configuration")
	}
	if c.Revision != "0" {
		if _, err := protocol.QualityInteger(c.Revision); err != nil {
			return err
		}
	}
	if c.Revision == "0" && c.Enabled {
		return errors.New("active quality config lacks revision")
	}
	seen := map[string]bool{}
	objects := map[string]bool{}
	for _, t := range c.Targets {
		if !protocol.QualitySlot(t.Slot) && !(userTargets && protocol.QualityObjectID(t.Slot)) {
			return errors.New("invalid quality slot")
		}
		objects[t.Slot] = true
		if len(objects) > protocol.QualityMaxObjects {
			return errors.New("too many quality objects")
		}
		if t.Family != "ipv4" && t.Family != "ipv6" {
			return errors.New("invalid quality family")
		}
		key := t.Slot + "/" + t.Family
		if !protocol.QualityProtocol(t.Protocol) {
			return errors.New("invalid quality protocol")
		}
		if c.Version == 2 {
			key += "/" + t.Protocol
			if t.Status == "active" && t.Source != "user" && (c.RegionID == "" || t.Region != c.RegionID) {
				return errors.New("quality region mismatch")
			}
		}
		if seen[key] {
			return errors.New("duplicate quality slot")
		}
		seen[key] = true
		if t.Status != "active" && t.Status != "paused" && t.Status != "unavailable" && !(c.Version == 2 && t.Status == "not_scheduled_legacy") {
			return errors.New("invalid quality status")
		}
		if t.ConnectTimeoutMS != 0 && (c.Semantics != protocol.QualityStagedSemantics || t.Protocol != "tcp" || !protocol.QualityValidTCPTimeout(t.ConnectTimeoutMS)) {
			return errors.New("invalid TCP connect timeout")
		}
		if t.Status != "active" {
			continue
		}
		if c.Version == 2 && c.Capabilities != nil {
			supported := false
			for _, l := range c.Capabilities.Lanes {
				if l.Family == t.Family && l.Protocol == t.Protocol {
					supported = l.Supported
				}
			}
			if !supported || c.Capabilities.ExcludedReason != "" {
				return errors.New("unsupported active quality lane")
			}
		}
		if !c.Enabled || (t.Family == "ipv6" && !c.IPv6) || t.Source != "catalog" && t.Source != "user" || (t.Source == "user") != userTargets {
			return errors.New("unauthorized quality target")
		}
		if t.Source == "user" {
			if err := qualityValidateUserTarget(c, t); err != nil {
				return err
			}
		}
		if len(t.ID) != 32 {
			return errors.New("invalid quality target ID")
		}
		if _, err := hex.DecodeString(t.ID); err != nil {
			return err
		}
		if _, err := protocol.QualityInteger(t.SlotRevision); err != nil {
			return err
		}
		slotRevision, _ := strconv.ParseInt(t.SlotRevision, 10, 64)
		configRevision, _ := strconv.ParseInt(c.Revision, 10, 64)
		if slotRevision > configRevision {
			return errors.New("quality slot revision exceeds config")
		}
		if t.Protocol == "tcp" {
			p := protocol.ProbeConfig{TCPConnect: &protocol.TCPConnectConfig{Host: t.Host, Port: t.Port}}
			if err := p.Validate(protocol.ProbeTypeTCPConnect); err != nil {
				return err
			}
		} else if t.Protocol == "icmp" {
			if t.Port != 0 {
				return errors.New("invalid ICMP port")
			}
			p := protocol.ProbeConfig{ICMPPing: &protocol.ICMPPingConfig{Target: t.Host, Count: 1}}
			if err := p.Validate(protocol.ProbeTypeICMPPing); err != nil {
				return err
			}
		} else {
			return errors.New("invalid quality protocol")
		}
	}
	return nil
}
func (q *qualityControl) install(c protocol.QualityConfig) bool {
	if qualityValidateConfigFor(c, q.userTargets) != nil {
		return false
	}
	if q.config != nil {
		old, _ := strconv.ParseInt(q.config.Revision, 10, 64)
		next, _ := strconv.ParseInt(c.Revision, 10, 64)
		if next < old {
			return false
		}
	}
	c.Targets = append([]protocol.QualityTarget(nil), c.Targets...)
	if q.config == nil || !reflect.DeepEqual(*q.config, c) {
		q.generation++
	}
	q.config = &c
	return true
}
func (r *Runner) observeQualityReport(optIn bool, response protocol.ReportResponse) {
	if r.quality == nil {
		return
	}
	if reason := r.qualityExclusion(); reason != "" {
		r.stopQuality(reason)
		return
	}
	if !response.Capabilities.NetworkQuality {
		r.stopQuality("capability_missing")
		return
	}
	q := r.quality
	q.mu.Lock()
	if optIn {
		if !q.allowed {
			q.generation++
		}
		q.allowed = true
		q.fetch = true
		if response.NetworkQuality != nil && q.install(*response.NetworkQuality) {
			q.fetch = false
		}
	}
	q.mu.Unlock()
	q.signal()
}
func (r *Runner) qualityHTTP(ctx context.Context, path string, body []byte, limit int, result any) error {
	return r.qualityHTTPWith(ctx, path, body, limit, result, false)
}

// qualityHTTPWith sends the targets header when the session negotiated user targets; without it the
// Server answers with the old stop format.
func (r *Runner) qualityHTTPWith(ctx context.Context, path string, body []byte, limit int, result any, userTargets bool) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	modern := r.trafficV185.Load()
	compressed := modern && path == "/api/v1/agent/network-quality"
	if compressed {
		var err error
		body, err = gzipAgentRequest(body)
		if err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(r.config.ServerURL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.config.Token)
	req.Header.Set(protocol.QualityTCPLossHeader, protocol.QualityTCPLossSemantics)
	if userTargets {
		req.Header.Set(protocol.QualityTargetsHeader, protocol.QualityTargetsUserV1)
		req.Header.Set(protocol.QualityObjectsHeader, "1")
	}
	if modern {
		protocol.PackFeatures(req.Header)
	}
	if compressed {
		req.Header.Set("Content-Encoding", "gzip")
	}
	resp, err := doAgentServerRequest(r.client, req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	wire, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit+1)))
	if err != nil {
		return err
	}
	if len(wire) > limit {
		return errors.New("quality response budget exceeded")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var envelope struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(wire, &envelope)
		if resp.StatusCode == 401 || resp.StatusCode == 403 || resp.StatusCode == 404 || envelope.Error.Code == "agent_disabled" || envelope.Error.Code == "unsupported" || envelope.Error.Code == "unavailable" {
			return qualityHTTPStatusError{
				status: resp.StatusCode,
				code:   envelope.Error.Code,
				auth:   true,
				msg:    errQualityAuthorization.Error(),
			}
		}
		return qualityHTTPStatusError{
			status: resp.StatusCode,
			code:   envelope.Error.Code,
			msg:    fmt.Sprintf("quality HTTP returned %s", resp.Status),
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(wire))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(result); err != nil {
		return err
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return errors.New("quality JSON trailing content")
	}
	return nil
}
func (r *Runner) fetchQualityConfig(ctx context.Context) (protocol.QualityConfig, error) {
	request := protocol.QualityConfigRequest{Epoch: strconv.FormatUint(r.epoch, 10), SessionID: r.sessionID}
	if r.qualityV2Supported.Load() {
		request.Version = 2
	}
	body, _ := json.Marshal(request)
	var c protocol.QualityConfig
	userTargets := r.qualityUserTargets.Load() && request.Version == 2
	err := r.qualityHTTPWith(ctx, "/api/v1/agent/network-quality/config", body, protocol.QualityConfigResponseLimit, &c, userTargets)
	if err == nil {
		if request.Version == 2 && c.Version != 2 {
			return c, errors.New("quality config negotiation mismatch")
		}
		err = qualityValidateConfigFor(c, userTargets)
	}
	return c, err
}
