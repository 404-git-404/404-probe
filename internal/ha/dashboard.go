package ha

import (
	"context"
	"time"
)

type Dashboard struct {
	Enabled bool   `json:"enabled"`
	Self    string `json:"self"`
	Home    string `json:"home"`
	Active  struct {
		Node  string    `json:"node"`
		Since time.Time `json:"since"`
		// Problem is what keeps the copy from being kept up to date.
		Problem string `json:"problem,omitempty"`
	} `json:"active"`
	Standby *DashboardStandby `json:"standby"`
	Data    struct {
		LastBaseAt         *time.Time `json:"last_base_at"`
		UploadedTodayBytes int64      `json:"uploaded_today_bytes"`
	} `json:"data"`
	AutoFailover bool    `json:"auto_failover"`
	Pending      bool    `json:"auto_failover_pending,omitempty"`
	Events       []Event `json:"events"`
	Alert        *string `json:"alert"`
}

type DashboardStandby struct {
	Node            string     `json:"node"`
	Version         string     `json:"version"`
	VersionMismatch bool       `json:"version_mismatch"`
	Status          string     `json:"status"`
	LagSeconds      int64      `json:"lag_seconds"`
	LastSyncAt      *time.Time `json:"last_sync_at"`
}

func when(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// A standby reports every minute and the panel reads that as often.
const reportGrace = 2 * time.Minute

type DashboardCache struct {
	standby string
	peer    nodeState
	events  []Event
}

func (a *Authority) RefreshDashboard(ctx context.Context) {
	cache := a.dashboard.Load()
	next := DashboardCache{}
	if cache != nil {
		next = *cache
	}
	if events, _, err := a.store.events(ctx); err == nil {
		next.events = events[:min(20, len(events))]
	}
	if standby := a.Lease().Standby; standby != next.standby {
		next.standby, next.peer = standby, nodeState{}
	}
	if next.standby != "" {
		var node nodeState
		if _, err := a.store.read(ctx, "nodes/"+next.standby, &node); err == nil {
			next.peer = node
		}
	}
	a.dashboard.Store(&next)
}

func (a *Authority) Dashboard() Dashboard {
	l, state := a.Lease(), a.state()
	home := l.Home
	if home != l.Holder && home != l.Standby {
		home = l.Holder // the first primary has left the pair
	}
	view := Dashboard{Enabled: true, Self: displayName(a.store.Node, l), Home: displayName(home, l),
		AutoFailover: state.Auto, Pending: state.Pending, Events: []Event{}}
	view.Active.Node, view.Active.Since = displayName(l.Holder, l), a.started
	view.Data.LastBaseAt, view.Data.UploadedTodayBytes = when(state.Sync.LastBase), state.Sync.UploadedToday
	view.Active.Problem = state.Sync.BaseError
	if a.denied.Load() {
		view.Active.Problem = ErrR2Denied.Error()
	}
	if cache := a.dashboard.Load(); cache != nil {
		for _, event := range cache.events {
			if event.To == l.Holder {
				view.Active.Since = event.At
				break
			}
		}
		for _, event := range cache.events {
			event.From, event.To = displayName(event.From, l), displayName(event.To, l)
			view.Events = append(view.Events, event)
		}
	}
	if l.Standby != "" {
		var peer nodeState
		if cache := a.dashboard.Load(); cache != nil && cache.standby == l.Standby {
			peer = cache.peer
		}
		view.Standby = dashboardStandby(displayName(l.Standby, l), peer, l, state.Sync, time.Now())
	}
	if view.Standby != nil && view.Standby.Status == "lost" {
		alert := "standby_lost"
		view.Alert = &alert
	} else if l.Holder != home {
		alert := "on_standby"
		view.Alert = &alert
	}
	return view
}

func dashboardStandby(name string, peer nodeState, lease Lease, sync Status, now time.Time) *DashboardStandby {
	s := &DashboardStandby{Node: name, Version: peer.Version, Status: "unknown", LagSeconds: -1}
	if peer.Updated.IsZero() {
		return s
	}
	s.VersionMismatch = peer.Version != "" && peer.Version != lease.Version
	// The standby works out its own lag when it reports. Only a report that
	// has stopped coming adds to it.
	s.LagSeconds = peer.LagSeconds
	s.LastSyncAt = when(peer.Generated)
	if s.LagSeconds == 0 {
		s.LastSyncAt = when(peer.Updated)
	}
	if peer.Generated.IsZero() {
		s.LagSeconds = -1
	}
	if s.LagSeconds >= 0 {
		if silent := now.Sub(peer.Updated) - reportGrace; silent > 0 {
			s.LagSeconds += int64(silent / time.Second)
		}
		// Data that cannot leave the primary is behind too, although the
		// standby has applied everything it was given.
		if sync.Stalled != nil {
			if waiting := now.Sub(*sync.Stalled); waiting > reportGrace {
				s.LagSeconds = max(s.LagSeconds, int64(waiting/time.Second))
			}
		}
	}
	switch {
	case now.Sub(peer.Updated) >= staleLease:
		s.Status = "lost"
	case peer.Role != "standby" || peer.NeedsBase || s.LagSeconds < 0:
	case sync.Rotating && s.LagSeconds < 600:
		s.Status = "ok"
	case s.LagSeconds >= 300:
		s.Status = "lost"
	case s.LagSeconds >= 60:
		s.Status = "lagging"
	default:
		s.Status = "ok"
	}
	return s
}
