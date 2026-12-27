package nearby

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"404-probe/internal/backup"
	"404-probe/internal/ha"
	"404-probe/internal/panel"
	"404-probe/internal/panelproto"
)

const (
	stateKey     = "nearby/state"
	reportPrefix = "nearby/report/"
	stateFormat  = 1
)

// State is what both machines follow. Only "nearby on" and "nearby off" on the
// machine on duty write it; it lies on R2 sealed like the rest of the pair's
// data. Cloudflare ids are how the program knows what it made.
type State struct {
	Format int    `json:"format"`
	Owner  string `json:"owner"` // random, in the name or comment of all we make
	// Active means both machines run the nearby panel.
	Active      bool   `json:"active"`
	Account     string `json:"account"`
	Zone        string `json:"zone"`
	ZoneName    string `json:"zone_name"`
	PanelOrigin string `json:"panel_origin"`
	AgentOrigin string `json:"agent_origin"`
	Nodes       []Node `json:"nodes"`

	WorkerName     string `json:"worker_name,omitempty"`
	WorkerVersion  string `json:"worker_version,omitempty"`
	PanelRecordID  string `json:"panel_record_id,omitempty"`
	RouteID        string `json:"route_id,omitempty"`
	RouteFailOpen  bool   `json:"route_fail_open,omitempty"`
	ExistingTunnel string `json:"existing_tunnel,omitempty"`
	RuleAdded      bool   `json:"rule_added,omitempty"` // our ingress rule in it
}

// Node is one machine of the pair.
type Node struct {
	ID          string    `json:"id"` // the HA node id
	Label       string    `json:"label"`
	Host        string    `json:"host"` // the backend address
	TunnelName  string    `json:"tunnel_name"`
	TunnelID    string    `json:"tunnel_id,omitempty"`
	TunnelToken string    `json:"tunnel_token,omitempty"`
	RecordID    string    `json:"record_id,omitempty"`
	Location    *Location `json:"location,omitempty"`
}

// Location is where a machine is, for choosing the near one.
type Location struct {
	panel.Location
	Manual bool `json:"manual,omitempty"` // typed in, kept on later runs
}

func (s *State) node(id string) *Node {
	for i := range s.Nodes {
		if s.Nodes[i].ID == id {
			return &s.Nodes[i]
		}
	}
	return nil
}

// made reports whether anything still exists at Cloudflare.
func (s *State) made() bool {
	for _, n := range s.Nodes {
		if n.TunnelID != "" || n.RecordID != "" {
			return true
		}
	}
	return s.WorkerName != "" || s.PanelRecordID != "" || s.RouteID != "" || s.RuleAdded
}

func (s *State) clone() *State {
	data, _ := json.Marshal(s)
	var copied State
	_ = json.Unmarshal(data, &copied)
	return &copied
}

// Report is what a machine says about its own panel program.
type Report struct {
	Node     string          `json:"node"`
	At       time.Time       `json:"at"`
	Version  string          `json:"version"`
	Running  bool            `json:"running"` // the nearby units are in place
	OK       bool            `json:"ok"`
	OKAt     time.Time       `json:"ok_at"`
	Location *panel.Location `json:"location,omitempty"`
	Problem  string          `json:"problem,omitempty"`
}

// reportFresh is how old a report may be; machines write one every minute.
const reportFresh = 3 * time.Minute

// pair is the HA pair as this machine sees it.
type pair struct {
	config ha.Config
	store  *ha.LeaseStore
	keys   ha.PanelKeys
}

var errNoPair = errors.New("这台机器没有开主备。就近访问要先开主备（404-probe-install ha init）")

func (e *Env) pair() (*pair, error) {
	if !ha.Configured(e.Paths.Root) {
		return nil, errNoPair
	}
	config, err := ha.LoadConfig(e.at(ha.ConfigPath))
	if err != nil {
		return nil, err
	}
	store, err := e.OpenStore(config)
	if err != nil {
		return nil, err
	}
	keys, err := ha.DerivePanelKeys(config)
	if err != nil {
		return nil, err
	}
	return &pair{config, store, keys}, nil
}

func (p *pair) workerKey() string { return panelproto.WorkerKeyText(p.keys.Worker) }

// state returns nil when nearby access was never set up.
func (p *pair) state(ctx context.Context) (*State, string, error) {
	data, etag, _, err := p.store.SealedGet(ctx, stateKey)
	if errors.Is(err, backup.ErrObjectMissing) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", errors.New("读不到 R2 上的就近访问设置")
	}
	var state State
	if json.Unmarshal(data, &state) != nil || state.Format != stateFormat || state.Owner == "" {
		return nil, "", errors.New("R2 上的就近访问设置看不懂（可能是更新版本写的），先把两台升到同一版本")
	}
	return &state, etag, nil
}

// record is the state on R2 as this run last saw it.
type stored struct {
	pair *pair
	etag string
}

func (s *stored) save(ctx context.Context, state *State) error {
	state.Format = stateFormat
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	etag, err := s.pair.store.SealedPut(ctx, stateKey, s.etag, data)
	if err != nil {
		if errors.Is(err, ha.ErrSealedChanged) {
			return errors.New("就近访问的设置刚被另一处改过，请重新运行")
		}
		return errors.New("写不进 R2")
	}
	s.etag = etag
	return nil
}

func (s *stored) remove(ctx context.Context) error {
	names, err := s.pair.store.SealedList(ctx, reportPrefix)
	if err != nil {
		return errors.New("读不到 R2")
	}
	for _, name := range append(names, stateKey) {
		if err := s.pair.store.SealedDelete(ctx, name); err != nil {
			return errors.New("删不掉 R2 上的就近访问设置")
		}
	}
	s.etag = ""
	return nil
}

func (p *pair) report(ctx context.Context, node string) (Report, bool) {
	data, _, _, err := p.store.SealedGet(ctx, reportPrefix+node)
	var report Report
	if err != nil || json.Unmarshal(data, &report) != nil {
		return Report{}, false
	}
	return report, true
}

func (p *pair) putReport(ctx context.Context, report Report) error {
	data, err := json.Marshal(report)
	if err != nil {
		return err
	}
	_, err = p.store.SealedPut(ctx, reportPrefix+report.Node, "*", data)
	return err
}

// The local copy of the settings, without connector tokens: what to tell the
// owner is left at Cloudflare when R2 can no longer be read.
const cacheDir = ha.WorkDirectory + "/nearby"

func (e *Env) cacheState(state *State) {
	if state == nil {
		_, _ = e.removeFile(cacheDir + "/state.json")
		return
	}
	copied := state.clone()
	for i := range copied.Nodes {
		copied.Nodes[i].TunnelToken = ""
	}
	data, err := json.MarshalIndent(copied, "", "  ")
	if err == nil {
		_ = os.MkdirAll(e.at(cacheDir), 0700)
		_, _ = e.writeFile(cacheDir+"/state.json", data, 0600, "")
	}
}

func (e *Env) cachedState() *State {
	data, err := os.ReadFile(e.at(cacheDir + "/state.json"))
	var state State
	if err != nil || json.Unmarshal(data, &state) != nil {
		return nil
	}
	return &state
}

// leftovers lists what is at Cloudflare, in the words of its web pages.
func leftovers(state *State) []string {
	if state == nil {
		return nil
	}
	var items []string
	add := func(format string, args ...any) { items = append(items, sprintf(format, args...)) }
	host := hostOf(state.PanelOrigin)
	if state.RouteID != "" {
		add("域名 %s → Workers 路由：删掉 %s/*", state.ZoneName, host)
	}
	if state.WorkerName != "" {
		add("账户 → Workers 和 Pages：删掉 %s", state.WorkerName)
	}
	if state.PanelRecordID != "" {
		add("域名 %s → DNS：删掉记录 %s", state.ZoneName, host)
	}
	for _, n := range state.Nodes {
		if n.RecordID != "" {
			add("域名 %s → DNS：删掉记录 %s", state.ZoneName, n.Host)
		}
	}
	for _, n := range state.Nodes {
		if n.TunnelID != "" {
			add("账户 → Zero Trust → Tunnels：删掉 %s", n.TunnelName)
		}
	}
	if state.RuleAdded {
		add("账户 → Zero Trust → Tunnels → 原来那条 Tunnel：删掉公共主机名 %s（别动 Agent 网址那一条）", host)
	}
	return items
}
