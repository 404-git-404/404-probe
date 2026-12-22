package ha

import (
	"context"
	"strings"
	"time"
)

type Dashboard struct {
	Enabled bool   `json:"enabled"`
	Self    string `json:"self"`
	Home    string `json:"home"`
	Active  struct {
		Node  string    `json:"node"`
		Since time.Time `json:"since"`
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
	if next.standby == "" {
		if home := a.Lease().Home; home != a.store.Node {
			next.standby = home
		} else if objects, err := a.store.objects.List(ctx, "nodes/"); err == nil {
			for _, object := range objects {
				name := strings.TrimPrefix(object.Name, "nodes/")
				if nodeName.MatchString(name) && name != a.store.Node {
					next.standby = name
					break
				}
			}
		}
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
	view := Dashboard{Enabled: true, Self: a.store.Node, Home: l.Home, AutoFailover: state.Auto,
		Pending: state.Pending, Events: []Event{}}
	view.Active.Node, view.Active.Since = l.Holder, a.started
	view.Data.LastBaseAt, view.Data.UploadedTodayBytes = when(state.Sync.LastBase), state.Sync.UploadedToday
	if cache := a.dashboard.Load(); cache != nil {
		if len(cache.events) > 0 {
			view.Events = cache.events
			for _, event := range cache.events {
				if event.To == l.Holder {
					view.Active.Since = event.At
					break
				}
			}
		}
		if cache.standby != "" {
			view.Standby = dashboardStandby(cache.standby, cache.peer, l, state.Sync, time.Now())
		}
	}
	if view.Standby != nil && view.Standby.Status == "lost" {
		alert := "standby_lost"
		view.Alert = &alert
	} else if l.Holder != l.Home {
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
	s.LagSeconds = lagSeconds(now, peer.Generated)
	s.LastSyncAt = when(peer.Generated)
	if peer.Role == "standby" && !peer.NeedsBase && peer.Term == lease.Term && peer.Generation == sync.Generation &&
		peer.Sequence == sync.Uploaded && sync.PendingBytes == 0 && sync.Generation != "" {
		s.LagSeconds = 0
		s.LastSyncAt = when(peer.Updated)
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
