//go:build linux

package ha_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"404-probe/internal/ha"
	"404-probe/internal/nearby"
	"404-probe/internal/nearby/nearbytest"
)

func onlyIngress(t *testing.T, w *nbWorld) []any {
	t.Helper()
	w.cf.Lock()
	defer w.cf.Unlock()
	return w.cf.Tunnels[nearbytest.ExistingID].Config["ingress"].([]any)
}

// account is what a snapshot of a finished setup must hold.
func (w *nbWorld) account() (tunnels, records, workers, routes int) {
	w.cf.Lock()
	defer w.cf.Unlock()
	return len(w.cf.Tunnels), len(w.cf.Records), len(w.cf.Workers), len(w.cf.Routes)
}

func (w *nbWorld) expectCounts(tunnels, records, workers, routes int) {
	w.t.Helper()
	a, b, c, d := w.account()
	if a != tunnels || b != records || c != workers || d != routes {
		w.t.Fatalf("account has %d tunnels, %d records, %d workers, %d routes; want %d %d %d %d\n%s",
			a, b, c, d, tunnels, records, workers, routes, w.cf.Snapshot())
	}
}

func (w *nbWorld) nothingSetUp(before string) {
	w.t.Helper()
	if after := w.cf.Snapshot(); after != before {
		w.t.Errorf("Cloudflare was not put back:\n--- before\n%s\n--- after\n%s", before, after)
	}
	for _, name := range w.pair.Objects() {
		if strings.Contains(name, "nearby/state") {
			w.t.Errorf("the settings are still on R2")
		}
	}
	// The other machine's timer fires once more, as it would within a minute.
	if err := w.standby().env.Sync(context.Background()); err != nil {
		w.t.Errorf("standby sync: %v", err)
	}
	for _, m := range w.machines {
		m.clean()
	}
	if !w.primary.on("404-probe-server.service") {
		w.t.Error("the Server on duty was left stopped")
	}
}

func TestNearbyOnFreshThenAgain(t *testing.T) {
	w := newNBWorld(t)
	before := onlyIngress(t, w)
	if err := w.on(); err != nil {
		t.Fatalf("on: %v\n%s", err, w.primary.output.text())
	}
	said := w.primary.output.text()
	for _, want := range []string{"https://panel.example.com", "现在可以删掉这个 Cloudflare 令牌", "会重启一次", "permissionGroupKeys=", "Cloudflare Tunnel → 编辑", "洛杉矶：Los Angeles（自动识别）", "法兰克福：Frankfurt（自动识别）"} {
		if !strings.Contains(said, want) {
			t.Errorf("output lacks %q", want)
		}
	}
	w.expectCounts(3, 4, 2, 2)
	w.cf.Lock()
	hosts := map[string]nearbytest.Record{}
	for _, r := range w.cf.Records {
		hosts[r.Name] = *r
	}
	var worker nearbytest.Worker
	for name, found := range w.cf.Workers {
		if strings.HasPrefix(name, "404-probe-nearby-") {
			worker = *found
		}
	}
	var route nearbytest.Route
	for _, found := range w.cf.Routes {
		if found.Pattern == "panel.example.com/*" {
			route = *found
		}
	}
	w.cf.Unlock()
	for _, host := range []string{"panel.example.com", "panel-lax.example.com", "panel-fra.example.com"} {
		if record := hosts[host]; record.Type != "CNAME" || !record.Proxied || !strings.HasPrefix(record.Comment, "404-probe-nearby ") {
			t.Errorf("record of %s: %+v", host, record)
		}
	}
	if hosts["panel.example.com"].Content != nearbytest.ExistingID+".cfargotunnel.com" {
		t.Errorf("the panel address does not lead to the existing tunnel")
	}
	if !worker.Hidden || worker.Var("AGENT_ORIGIN") != agentOrigin || !strings.Contains(worker.Var("REPLICAS"), `"lat":34.05`) {
		t.Errorf("worker: hidden %v, %+v", worker.Hidden, worker.Bindings)
	}
	if route.FailOpen == nil || !*route.FailOpen {
		t.Error("the route does not fail open")
	}

	// The existing tunnel has one rule more and nothing else changed.
	after := onlyIngress(t, w)
	if len(after) != len(before)+1 {
		t.Fatalf("ingress: %v", after)
	}
	added := after[2].(map[string]any)
	if added["hostname"] != "panel.example.com" || added["service"] != "http://127.0.0.1:8080" || added["originRequest"] == nil {
		t.Errorf("the added rule: %v", added)
	}
	if !reflect.DeepEqual(append(append([]any{}, after[:2]...), after[3:]...), before) {
		t.Errorf("other rules changed: %v", after)
	}
	w.cf.Lock()
	config, _ := json.Marshal(w.cf.Tunnels[nearbytest.ExistingID].Config)
	w.cf.Unlock()
	for _, kept := range []string{`"warp-routing":{"enabled":false}`, `12345678901234567890`, `"future":{"x":1}`} {
		if !strings.Contains(string(config), kept) {
			t.Errorf("lost %s", kept)
		}
	}

	for _, m := range w.machines {
		for _, unit := range []string{"404-probe-panel.service", "404-probe-panel-tunnel.service", "404-probe-nearby.timer"} {
			if !m.on(unit) {
				t.Errorf("%s: %s does not run", m.node, unit)
			}
		}
		side := m.read("/etc/404-probe/panel-server.json")
		if !strings.Contains(side, "peer_key") || strings.Contains(side, "session_key") || strings.Contains(side, "worker_key") {
			t.Errorf("%s: the Server's copy holds too much: %s", m.node, side)
		}
	}
	if w.primary.restarts["404-probe-server.service"] != 1 || w.standby().on("404-probe-server.service") {
		t.Errorf("Server restarts %d; standby Server running %v", w.primary.restarts["404-probe-server.service"], w.standby().on("404-probe-server.service"))
	}
	w.secretsKept()

	// Again: nothing is made twice and nothing is restarted.
	snapshot := w.cf.Snapshot()
	w.primary.output.said.Reset()
	if err := w.on("", "", "", "y", "", ""); err != nil {
		t.Fatalf("second on: %v\n%s", err, w.primary.output.text())
	}
	if w.cf.Snapshot() != snapshot {
		t.Errorf("a second run changed Cloudflare:\n%s\n---\n%s", snapshot, w.cf.Snapshot())
	}
	for _, m := range w.machines {
		if m.restarts["404-probe-panel.service"]+m.restarts["404-probe-panel-tunnel.service"] != 0 {
			t.Errorf("%s: restarted without a change: %v", m.node, m.restarts)
		}
	}
	if w.primary.restarts["404-probe-server.service"] != 1 {
		t.Errorf("the Server was restarted again")
	}

	// Status needs no token and works on either machine.
	for _, m := range w.machines {
		if err := m.env.Sync(context.Background()); err != nil {
			t.Fatalf("sync: %v", err)
		}
	}
	w.standby().output.said.Reset()
	if err := w.standby().env.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	status := w.standby().output.text()
	for _, want := range []string{"https://panel.example.com", "「洛杉矶」（当班机）：正常", "「法兰克福」（备机）：正常", "时钟差：0 秒", "Worker：不需要更新"} {
		if !strings.Contains(status, want) {
			t.Errorf("status lacks %q:\n%s", want, status)
		}
	}
	line, err := w.primary.env.Summary(context.Background())
	if err != nil || !strings.Contains(line, "已开启 https://panel.example.com") {
		t.Errorf("summary %q: %v", line, err)
	}
	if w.standby().output.secrets != 0 {
		t.Error("status asked for a token")
	}
}

// Every change Cloudflare refuses takes the run back completely.
func TestNearbyOnUndoneAtEveryStep(t *testing.T) {
	probe := newNBWorld(t)
	if err := probe.on(); err != nil {
		t.Fatal(err)
	}
	changes := probe.cf.Changes()
	if changes < 12 {
		t.Fatalf("only %d changes", changes)
	}
	for step := 1; step <= changes; step++ {
		w := newNBWorld(t)
		before := w.cf.Snapshot()
		var failed string
		w.cf.Fault = func(method, path string, change int) nearbytest.Fault {
			if change == step {
				failed = method + " " + path
				return nearbytest.Fault{Status: 403, Code: 10000, Message: "Authentication error"}
			}
			return nearbytest.Fault{}
		}
		err := w.on()
		if err == nil {
			t.Errorf("step %d (%s): no error", step, failed)
			continue
		}
		if !strings.Contains(err.Error(), "权限") {
			t.Errorf("step %d (%s): %v", step, failed, err)
		}
		w.nothingSetUp(before)
		if t.Failed() {
			t.Fatalf("after step %d (%s):\n%s", step, failed, w.primary.output.text())
		}
	}
}

// A change whose reply is lost, made or not, is looked up and never made twice.
func TestNearbyOnUncertainReplies(t *testing.T) {
	probe := newNBWorld(t)
	if err := probe.on(); err != nil {
		t.Fatal(err)
	}
	changes := probe.cf.Changes()
	for _, applied := range []bool{true, false} {
		for step := 1; step <= changes; step++ {
			w := newNBWorld(t)
			before := w.cf.Snapshot()
			var failed string
			w.cf.Fault = func(method, path string, change int) nearbytest.Fault {
				if change == step {
					failed = method + " " + path
					return nearbytest.Fault{Status: 504, Message: "timeout", Applied: applied}
				}
				return nearbytest.Fault{}
			}
			err := w.on()
			// The existing tunnel is written once only: not applied, the run fails.
			if strings.Contains(failed, nearbytest.ExistingID) && !applied {
				if err == nil {
					t.Errorf("step %d: a lost write of the existing tunnel was not noticed", step)
				}
				w.nothingSetUp(before)
				continue
			}
			if err != nil {
				t.Fatalf("step %d (%s, applied %v): %v\n%s", step, failed, applied, err, w.primary.output.text())
			}
			w.expectCounts(3, 4, 2, 2)
			if t.Failed() {
				t.FailNow()
			}
		}
	}
}

func TestNearbyOnLocalFailuresUndone(t *testing.T) {
	for name, break_ := range map[string]func(*nbWorld){
		"the standby never starts":     func(w *nbWorld) { w.standbyIdle = true },
		"the connector does not start": func(w *nbWorld) { w.primary.failStart = "404-probe-panel-tunnel.service" },
		"the Agent address stops working": func(w *nbWorld) {
			w.agentDown = func() bool {
				for _, rule := range w.cf.Tunnels[nearbytest.ExistingID].Config["ingress"].([]any) {
					if rule.(map[string]any)["hostname"] == "panel.example.com" {
						return true
					}
				}
				return false
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newNBWorld(t)
			before := w.cf.Snapshot()
			break_(w)
			err := w.on()
			if err == nil {
				t.Fatalf("no error:\n%s", w.primary.output.text())
			}
			t.Log(err)
			w.nothingSetUp(before)
		})
	}
}

func TestNearbyOnRefusesWhatIsNotOurs(t *testing.T) {
	proxied := func(name string) *nearbytest.Record {
		return &nearbytest.Record{ID: "theirs", Type: "A", Name: name, Content: "192.0.2.1", Proxied: true}
	}
	for name, test := range map[string]struct {
		setUp func(*nearbytest.Cloudflare)
		want  string
	}{
		"panel record":   {func(c *nearbytest.Cloudflare) { c.Records["theirs"] = proxied("panel.example.com") }, "panel.example.com 已经有一条 A 记录"},
		"backend record": {func(c *nearbytest.Cloudflare) { c.Records["theirs"] = proxied("panel-fra.example.com") }, "panel-fra.example.com 已经有一条"},
		"route": {func(c *nearbytest.Cloudflare) {
			c.Routes["theirs"] = &nearbytest.Route{ID: "theirs", Pattern: "panel.example.com/*", Script: "someone-elses"}
		}, "panel.example.com/*"},
		"tunnel rule": {func(c *nearbytest.Cloudflare) {
			config := c.Tunnels[nearbytest.ExistingID].Config
			config["ingress"] = append([]any{map[string]any{"hostname": "panel.example.com", "service": "http://127.0.0.1:1"}}, config["ingress"].([]any)...)
		}, "不是本程序加的"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newNBWorld(t)
			test.setUp(w.cf)
			before := w.cf.Snapshot()
			err := w.on()
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("got %v", err)
			}
			if w.cf.Changes() != 0 {
				t.Errorf("made %d changes", w.cf.Changes())
			}
			w.nothingSetUp(before)
		})
	}
}

func TestNearbyOnSaysWhatIsWrongWithTheToken(t *testing.T) {
	for denied, want := range map[string]string{
		"zone": "区域 → 区域 → 读取", "dns": "区域 → DNS → 编辑", "routes": "区域 → Workers 路由 → 编辑",
		"workers": "账户 → Workers 脚本 → 编辑", "tunnel": "账户 → Cloudflare Tunnel → 编辑",
	} {
		w := newNBWorld(t)
		w.cf.Denied[denied] = true
		before := w.cf.Snapshot()
		err := w.on()
		if err == nil || !strings.Contains(err.Error(), want) || w.cf.Changes() != 0 {
			t.Errorf("without %s: %v (%d changes)", denied, err, w.cf.Changes())
		}
		w.nothingSetUp(before)
	}
	w := newNBWorld(t)
	w.cf.Fault = func(string, string, int) nearbytest.Fault {
		return nearbytest.Fault{Status: 401, Code: 1000, Message: "Invalid API Token"}
	}
	if err := w.on(); err == nil || !strings.Contains(err.Error(), "令牌不对") {
		t.Errorf("wrong token: %v", err)
	}
}

func TestNearbyExistingTunnelChangedMeanwhile(t *testing.T) {
	w := newNBWorld(t)
	reads := 0
	theirs := map[string]any{"hostname": "new.example.com", "service": "http://127.0.0.1:2"}
	w.cf.After = func(method, path string) {
		if method == "GET" && strings.Contains(path, nearbytest.ExistingID+"/configurations") {
			// The third read is the one that writes; change it just before.
			if reads++; reads == 2 {
				w.cf.Lock()
				config := w.cf.Tunnels[nearbytest.ExistingID].Config
				config["ingress"] = append([]any{theirs}, config["ingress"].([]any)...)
				w.cf.Unlock()
			}
		}
	}
	err := w.on()
	if err == nil || !strings.Contains(err.Error(), "刚被别处改了") {
		t.Fatalf("got %v", err)
	}
	ingress := onlyIngress(t, w)
	if len(ingress) != 4 || ingress[0].(map[string]any)["hostname"] != "new.example.com" {
		t.Errorf("their change was not kept: %v", ingress)
	}
	w.expectCounts(1, 1, 1, 1)
}

func TestNearbyLeavesALocallyManagedTunnelAlone(t *testing.T) {
	w := newNBWorld(t)
	w.cf.Tunnels[nearbytest.ExistingID].Source = "local"
	before := onlyIngress(t, w)
	w.agentDown = func() bool { return false }
	if err := w.on(); err != nil {
		t.Fatalf("on: %v\n%s", err, w.primary.output.text())
	}
	if !reflect.DeepEqual(onlyIngress(t, w), before) {
		t.Error("the tunnel was written")
	}
	if !strings.Contains(w.primary.output.text(), "免费额度用完那天面板网址会打不开") {
		t.Error("the user was not told")
	}
}

func TestNearbyRouteWithoutFailOpen(t *testing.T) {
	for _, behaviour := range []string{"ignore", "reject"} {
		w := newNBWorld(t)
		w.cf.FailOpen = behaviour
		if err := w.on(); err != nil {
			t.Fatalf("%s: %v\n%s", behaviour, err, w.primary.output.text())
		}
		if !strings.Contains(w.primary.output.text(), "失败时开放") {
			t.Errorf("%s: no instructions", behaviour)
		}
	}
}

func TestNearbyLocationTypedIn(t *testing.T) {
	w := newNBWorld(t)
	w.noLocation = true
	if err := w.on("panel.example.com", "", "", "y", "not a place", "31.2,121.5", ""); err != nil {
		t.Fatalf("on: %v\n%s", err, w.primary.output.text())
	}
	w.cf.Lock()
	defer w.cf.Unlock()
	for _, worker := range w.cf.Workers {
		if list := worker.Var("REPLICAS"); list != "" && !strings.Contains(list, `"lat":31.2,"lon":121.5`) {
			t.Errorf("replicas: %s", list)
		}
	}
}

func TestNearbyPreflight(t *testing.T) {
	for name, test := range map[string]struct {
		setUp func(*nbWorld)
		want  string
	}{
		"not on duty":     {func(w *nbWorld) { w.pair.SetLease(nodeFRA, nodeLAX) }, "这台不是当班机"},
		"no standby":      {func(w *nbWorld) { w.pair.SetLease(nodeLAX, "") }, "还没有备机"},
		"versions":        {func(w *nbWorld) { w.pair.Report(nodeFRA, "v1.9.0", 0, 0) }, "版本不同"},
		"clocks":          {func(w *nbWorld) { w.pair.Report(nodeFRA, nearbyVersion, 15*time.Second, 0) }, "时钟差"},
		"standby away":    {func(w *nbWorld) { w.pair.Report(nodeFRA, nearbyVersion, 0, 10*time.Minute) }, "备机不在线"},
		"old cloudflared": {func(w *nbWorld) { w.primary.oldFlag = true }, "版本太旧"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newNBWorld(t)
			before := w.cf.Snapshot()
			test.setUp(w)
			w.primary.output.answers = []string{"panel.example.com", "", "", "y"}
			err := w.primary.env.On(context.Background(), nearby.Options{})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("got %v", err)
			}
			if len(w.primary.output.asked) != 0 || w.cf.Changes() != 0 {
				t.Errorf("asked %v", w.primary.output.asked)
			}
			w.nothingSetUp(before)
		})
	}
}

// joinAnother replaces the standby with a new machine.
func (w *nbWorld) joinAnother(node string) *nbBox {
	old := w.standby()
	old.active = map[string]bool{}
	m := w.addMachine(node, "127.0.0.1:18976", "127.0.0.1:8082", 35.68, 139.69, "Tokyo")
	delete(w.machines, nodeFRA)
	w.machines[nodeFRA] = m // standby() and its timer
	w.pair.SetLease(nodeLAX, node)
	w.pair.Report(node, nearbyVersion, 0, 0)
	return m
}

func TestNearbyNewStandby(t *testing.T) {
	w := newNBWorld(t)
	if err := w.on(); err != nil {
		t.Fatal(err)
	}
	const node = "nrt-0000000c"
	m := w.joinAnother(node)
	nearby.Hooks{Env: m.env}.Joined(context.Background())
	if !strings.Contains(m.output.text(), "ha nearby on") {
		t.Errorf("a new standby is not told: %s", m.output.text())
	}
	w.pair.Report(nodeLAX, nearbyVersion, 0, 0)
	w.primary.output.answers = []string{"", "", "东京", "y", "", ""}
	if err := w.primary.env.On(context.Background(), nearby.Options{}); err != nil {
		t.Fatalf("on: %v\n%s", err, w.primary.output.text())
	}
	w.expectCounts(3, 4, 2, 2)
	snapshot := w.cf.Snapshot()
	if strings.Contains(snapshot, "panel-fra") || !strings.Contains(snapshot, "panel-nrt.example.com") {
		t.Errorf("the old standby's things were not replaced:\n%s", snapshot)
	}
}

// A failed repair leaves what was on before as it was.
func TestNearbyFailedRepairKeepsItOn(t *testing.T) {
	w := newNBWorld(t)
	if err := w.on(); err != nil {
		t.Fatal(err)
	}
	before := w.cf.Snapshot()
	const node = "nrt-0000000c"
	w.joinAnother(node)
	w.standbyIdle = true
	w.pair.Report(nodeLAX, nearbyVersion, 0, 0)
	w.primary.output.answers = []string{"", "", "", "y", "", ""}
	if err := w.primary.env.On(context.Background(), nearby.Options{}); err == nil {
		t.Fatal("the new standby never started, yet on succeeded")
	}
	if after := w.cf.Snapshot(); after != before {
		t.Errorf("Cloudflare was not put back:\n%s\n---\n%s", before, after)
	}
	if !w.primary.on("404-probe-panel.service") || !w.primary.on("404-probe-panel-tunnel.service") {
		t.Error("the machine on duty stopped serving")
	}
}

func TestNearbyOff(t *testing.T) {
	w := newNBWorld(t)
	before := w.cf.Snapshot()
	if err := w.on(); err != nil {
		t.Fatal(err)
	}
	if err := (nearby.Hooks{Env: w.primary.env}).Guard(context.Background()); err == nil || !strings.Contains(err.Error(), "ha nearby off") {
		t.Errorf("ha leave was not refused: %v", err)
	}
	if err := w.off(false); err != nil {
		t.Fatalf("off: %v\n%s", err, w.primary.output.text())
	}
	w.nothingSetUp(before)
	if err := (nearby.Hooks{Env: w.primary.env}).Guard(context.Background()); err != nil {
		t.Errorf("ha leave still refused: %v", err)
	}
	for _, name := range w.pair.Objects() {
		if strings.Contains(name, "nearby/") {
			t.Errorf("left on R2: %s", name)
		}
	}
}

func TestNearbyOffWithoutToken(t *testing.T) {
	w := newNBWorld(t)
	before := w.cf.Snapshot()
	if err := w.on(); err != nil {
		t.Fatal(err)
	}
	full := w.cf.Snapshot()
	secrets := w.primary.output.secrets
	w.primary.output.said.Reset()
	if err := w.off(true); err != nil {
		t.Fatalf("off --local: %v", err)
	}
	if w.cf.Snapshot() != full || w.primary.output.secrets != secrets {
		t.Error("off --local touched Cloudflare or asked for a token")
	}
	if err := w.standby().env.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	said := w.primary.output.text()
	for _, want := range []string{"panel.example.com/*", "404-probe-nearby-", "panel-lax.example.com", "404-probe-panel-", "公共主机名 panel.example.com"} {
		if !strings.Contains(said, want) {
			t.Errorf("not listed: %s\n%s", want, said)
		}
	}
	for _, m := range w.machines {
		m.clean()
	}
	// Later, with a token, the rest goes too.
	if err := w.off(false); err != nil {
		t.Fatalf("off: %v\n%s", err, w.primary.output.text())
	}
	w.nothingSetUp(before)
}

func TestNearbyTokenFile(t *testing.T) {
	w := newNBWorld(t)
	file := w.primary.path("/root/token")
	w.primary.write("/root/token", nearbytest.Token+"\n")
	w.fresh()
	w.primary.output.answers = []string{"panel.example.com", "", "", "y", "", ""}
	err := w.primary.env.On(context.Background(), nearby.Options{TokenFile: file})
	if err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("a readable token file: %v", err)
	}
}

func TestNearbySync(t *testing.T) {
	w := newNBWorld(t)
	if err := w.on(); err != nil {
		t.Fatal(err)
	}
	m := w.standby()
	before := m.files()["/etc/404-probe-panel/panel.json"]
	w.pair.SetOffline(true)
	if err := m.env.Sync(context.Background()); err == nil {
		t.Error("no error while R2 cannot be read")
	}
	if !m.on("404-probe-panel.service") || m.files()["/etc/404-probe-panel/panel.json"] != before {
		t.Error("things changed while R2 could not be read")
	}
	w.pair.SetOffline(false)
	// Taken over: nothing on the machines needs doing.
	w.pair.SetLease(nodeFRA, nodeLAX)
	m.active["404-probe-server.service"] = true
	m.serverPanel = true
	w.fresh()
	if err := m.env.Sync(context.Background()); err != nil {
		t.Fatalf("sync after takeover: %v", err)
	}
	if m.restarts["404-probe-server.service"] != 0 || m.restarts["404-probe-panel.service"] != 0 {
		t.Errorf("restarted on takeover: %v", m.restarts)
	}
	// A panel program of the version before is restarted.
	m.panelVersion = "v1.9.0"
	if err := m.env.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if m.restarts["404-probe-panel.service"] != 1 {
		t.Errorf("an old panel program was not restarted")
	}
	// A standby that was forgotten cleans up.
	w.pair.SetLease(nodeFRA, "")
	if err := w.primary.env.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	w.primary.clean()
	if !w.primary.on("404-probe-nearby.timer") {
		t.Error("the timer should stay")
	}
}

func TestNearbyRemoveWhenThePairEnds(t *testing.T) {
	w := newNBWorld(t)
	if err := w.on(); err != nil {
		t.Fatal(err)
	}
	m := w.standby()
	m.output.said.Reset()
	if err := (nearby.Hooks{Env: m.env}).Remove(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	m.clean()
	if m.on("404-probe-nearby.timer") || !strings.Contains(m.output.text(), "panel-fra.example.com") || strings.Contains(m.output.text(), "panel-lax.example.com") {
		t.Errorf("a leaving standby: %s", m.output.text())
	}
	w.pair.SetOffline(true)
	w.primary.output.said.Reset()
	if err := (nearby.Hooks{Env: w.primary.env}).Remove(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	w.primary.clean()
	for _, want := range []string{"panel-lax.example.com", "panel-fra.example.com", "panel.example.com/*"} {
		if !strings.Contains(w.primary.output.text(), want) {
			t.Errorf("not listed without R2: %s\n%s", want, w.primary.output.text())
		}
	}
}

// Regression test: Sync must restart the Server on duty at most once per
// panel-server configuration digest, regardless of elapsed time; a changed
// configuration may trigger one new restart; user-run "ha nearby on" is not
// blocked by the marker.
func TestNearbySyncRestartsServerOncePerConfig(t *testing.T) {
	w := newNBWorld(t)
	now := time.Now()
	w.primary.env.Now = func() time.Time { return now }
	if err := w.on(); err != nil {
		t.Fatalf("on: %v", err)
	}
	if got := w.primary.restarts["404-probe-server.service"]; got != 1 {
		t.Fatalf("initial restarts = %d, want 1", got)
	}

	// Simulate a persistent Server-side refusal with the same config.
	w.primary.mu.Lock()
	w.primary.serverRefusesPanel = true
	w.primary.serverPanel = false
	w.primary.mu.Unlock()

	for _, jump := range []time.Duration{20 * time.Minute, 24 * time.Hour} {
		now = now.Add(jump)
		err := w.primary.env.Sync(context.Background())
		if err == nil {
			t.Fatalf("sync after +%v: expected error when Server refuses panel", jump)
		}
		if got := w.primary.restarts["404-probe-server.service"]; got != 1 {
			t.Fatalf("sync after +%v restarted Server again (total %d, want 1)", jump, got)
		}
	}

	// Status explains why auto-restart stopped and how to handle it.
	w.primary.output.said.Reset()
	if err := w.primary.env.Status(context.Background()); err != nil {
		t.Fatalf("status: %v", err)
	}
	status := w.primary.output.text()
	if !strings.Contains(status, "journalctl -u 404-probe-server") {
		t.Errorf("status does not explain how to investigate:\n%s", status)
	}

	// Changing the Server-side configuration relative to the recorded digest
	// allows one new auto-restart, and no more after that.
	w.primary.write("/var/lib/404-probe-ha/nearby/server-restarted", "0000000000000000000000000000000000000000000000000000000000000000\n")
	now = now.Add(20 * time.Minute)
	if err := w.primary.env.Sync(context.Background()); err == nil {
		t.Fatal("expected error while Server still refuses panel")
	}
	if got := w.primary.restarts["404-probe-server.service"]; got != 2 {
		t.Fatalf("after config change, restarts = %d, want 2", got)
	}
	// Still refuses with the new config: must not restart a third time.
	now = now.Add(24 * time.Hour)
	if err := w.primary.env.Sync(context.Background()); err == nil {
		t.Fatal("expected error on subsequent sync")
	}
	if got := w.primary.restarts["404-probe-server.service"]; got != 2 {
		t.Fatalf("repeated sync with unchanged config restarted again: %d, want 2", got)
	}

	// User explicitly running "ha nearby on" is NOT restricted by the marker.
	now = time.Now()
	w.primary.mu.Lock()
	w.primary.serverRefusesPanel = false
	w.primary.serverPanel = false
	w.primary.mu.Unlock()
	if err := w.on("", "", "", "y", "", ""); err != nil {
		t.Fatalf("user-run on should restart Server despite marker: %v\n%s", err, w.primary.output.text())
	}
	if got := w.primary.restarts["404-probe-server.service"]; got != 3 {
		t.Fatalf("user-run on did not restart Server: restarts = %d, want 3", got)
	}
}

// A Server paused for a handover must not be restarted by the timer, also on a
// machine that never restarted it before: that restart broke the takeover.
func TestNearbySyncLeavesAPausedServerAlone(t *testing.T) {
	w := newNBWorld(t)
	if err := w.on(); err != nil {
		t.Fatalf("on: %v", err)
	}
	const marker = "/var/lib/404-probe-ha/nearby/server-restarted"
	w.primary.write(marker, "")
	pause := func(paused bool) {
		w.primary.mu.Lock()
		defer w.primary.mu.Unlock()
		w.primary.serverPaused = paused
	}
	pause(true)
	if err := w.primary.env.Sync(context.Background()); err == nil {
		t.Fatal("expected the sync to report a Server that does not answer")
	}
	if got := w.primary.restarts["404-probe-server.service"]; got != 1 {
		t.Fatalf("a paused Server was restarted: %d restarts, want the 1 of \"on\"", got)
	}
	pause(false)
	if err := w.primary.env.Sync(context.Background()); err != nil {
		t.Fatalf("sync after the handover: %v", err)
	}
	if got := w.primary.restarts["404-probe-server.service"]; got != 1 {
		t.Fatalf("restarted after the handover: %d restarts", got)
	}
}

// A pending handoff on R2 (before Server pauses to 503), an unexpected HTTP
// status, or a role switch during "ha nearby on" must never restart Server.
func TestNearbyLeavesServerAloneDuringPendingHandoffAndRoleChange(t *testing.T) {
	w := newNBWorld(t)
	if err := w.on(); err != nil {
		t.Fatalf("on: %v", err)
	}
	const marker = "/var/lib/404-probe-ha/nearby/server-restarted"
	w.primary.write(marker, "")

	// Server answers 404 (panel not yet loaded), but a handoff is pending on R2.
	w.primary.mu.Lock()
	w.primary.serverPanel = false
	w.primary.mu.Unlock()
	pairing := w.pair.(*ha.NearbyPairing)
	pairing.SetHandoff(nodeFRA, 1)
	if err := w.primary.env.Sync(context.Background()); err == nil || !strings.Contains(err.Error(), "正在换班") {
		t.Fatalf("sync with pending handoff: %v", err)
	}
	if got := w.primary.restarts["404-probe-server.service"]; got != 1 {
		t.Fatalf("Server was restarted while handoff was pending: %d restarts", got)
	}
	pairing.ClearHandoff()

	// Unexpected non-5xx status (e.g. 429) must also not restart Server.
	w.primary.mu.Lock()
	w.primary.serverStatus = http.StatusTooManyRequests
	w.primary.mu.Unlock()
	if err := w.primary.env.Sync(context.Background()); err == nil {
		t.Fatal("expected error on HTTP 429")
	}
	if got := w.primary.restarts["404-probe-server.service"]; got != 1 {
		t.Fatalf("Server was restarted on HTTP 429: %d restarts", got)
	}
	w.primary.mu.Lock()
	w.primary.serverStatus = 0
	w.primary.mu.Unlock()

	// Manual "ha nearby on": if the lease moves away before activate(), Server
	// on the demoted node must not be restarted.
	w.cf.After = func(method, path string) {
		if method == http.MethodPut && strings.Contains(path, "/workers/scripts/") {
			w.pair.SetLease(nodeFRA, nodeLAX)
		}
	}
	if err := w.on("", "", "", "y", "", ""); err == nil || !strings.Contains(err.Error(), "已经不是当班机") {
		t.Fatalf("on after role change: %v", err)
	}
	if got := w.primary.restarts["404-probe-server.service"]; got != 1 {
		t.Fatalf("demoted Server was restarted by manual on: %d restarts", got)
	}
}

// A request left behind by a handover that never finished (its Server was
// restarted midway, so nobody removed it and the term did not change) must not
// keep the machine on duty "handing over" for good.
func TestNearbyForgetsAnAbandonedHandoff(t *testing.T) {
	w := newNBWorld(t)
	if err := w.on(); err != nil {
		t.Fatalf("on: %v", err)
	}
	const marker = "/var/lib/404-probe-ha/nearby/server-restarted"
	pairing := w.pair.(*ha.NearbyPairing)
	for _, tc := range []struct {
		name      string
		requested time.Time
		pending   bool
	}{
		{"just asked", time.Now(), true},
		{"the standby still waits", time.Now().Add(-4 * time.Minute), true},
		{"ten minutes, within the clock error", time.Now().Add(-10*time.Minute - 30*time.Second), true},
		{"a standby clock slightly ahead", time.Now().Add(30 * time.Second), true},
		{"long abandoned", time.Now().Add(-12 * time.Minute), false},
		{"no time at all", time.Time{}, false},
		{"far in the future", time.Now().Add(time.Hour), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w.primary.write(marker, "")
			w.primary.mu.Lock()
			w.primary.serverPanel = false
			before := w.primary.restarts["404-probe-server.service"]
			w.primary.mu.Unlock()
			pairing.SetHandoffAt(nodeFRA, 1, tc.requested.UTC())
			defer pairing.ClearHandoff()
			err := w.primary.env.Sync(context.Background())
			restarts := w.primary.restarts["404-probe-server.service"] - before
			if tc.pending {
				if err == nil || !strings.Contains(err.Error(), "正在换班") || restarts != 0 {
					t.Fatalf("handover in progress: %d restarts, %v", restarts, err)
				}
			} else if err != nil || restarts != 1 {
				t.Fatalf("abandoned request: %d restarts, %v", restarts, err)
			}
		})
	}
}

// If the Agent address itself is not proxied by Cloudflare, EdgeTransport would
// dial a non-Cloudflare origin for the new panel/backend names; plan() must
// reject this upfront before creating any Cloudflare resources.
func TestNearbyRejectsUnproxiedAgentHost(t *testing.T) {
	w := newNBWorld(t)
	w.cf.Lock()
	w.cf.Records["r-agent"].Proxied = false
	w.cf.Unlock()
	before := w.cf.Snapshot()
	err := w.on()
	if err == nil || !strings.Contains(err.Error(), "没有开启代理") {
		t.Fatalf("expected unproxied agent host rejection, got %v", err)
	}
	if w.cf.Snapshot() != before || w.cf.Changes() != 0 {
		t.Fatalf("Cloudflare was changed despite unproxied agent host (changes=%d)", w.cf.Changes())
	}
}

// Existing tunnel: wildcard rules with paths are placed after our panel rule,
// and user-added path-scoped rules for panelHost are preserved on repeat "on".
func TestNearbyExistingTunnelPathAndWildcardRules(t *testing.T) {
	w := newNBWorld(t)
	w.cf.Lock()
	cfg := w.cf.Tunnels[nearbytest.ExistingID].Config
	wildPath := map[string]any{"hostname": "*.example.com", "path": "^/api/.*", "service": "http://127.0.0.1:9999"}
	oldIngress := cfg["ingress"].([]any)
	cfg["ingress"] = append([]any{wildPath}, oldIngress...)
	w.cf.Unlock()

	if err := w.on(); err != nil {
		t.Fatalf("on: %v\n%s", err, w.primary.output.text())
	}
	ingress := onlyIngress(t, w)
	panelIdx, wildIdx := -1, -1
	for i, rule := range ingress {
		entry := rule.(map[string]any)
		if entry["hostname"] == "panel.example.com" && entry["path"] == nil {
			panelIdx = i
		}
		if entry["hostname"] == "*.example.com" && entry["path"] == "^/api/.*" {
			wildIdx = i
		}
	}
	if panelIdx < 0 || wildIdx < 0 || panelIdx > wildIdx {
		t.Fatalf("panel rule (idx %d) should precede wildcard path rule (idx %d): %v", panelIdx, wildIdx, ingress)
	}

	// Add a user path-scoped rule for panel.example.com before our rule; repeat
	// "on" must not overwrite it.
	hookRule := map[string]any{"hostname": "panel.example.com", "path": "/hook", "service": "http://127.0.0.1:9876"}
	w.cf.Lock()
	cfg = w.cf.Tunnels[nearbytest.ExistingID].Config
	cfg["ingress"] = append([]any{hookRule}, cfg["ingress"].([]any)...)
	w.cf.Unlock()

	if err := w.on("", "", "", "y", "", ""); err != nil {
		t.Fatalf("repeat on: %v\n%s", err, w.primary.output.text())
	}
	after := onlyIngress(t, w)
	hooks, catchalls := 0, 0
	for _, rule := range after {
		entry := rule.(map[string]any)
		if entry["hostname"] == "panel.example.com" {
			if entry["path"] == "/hook" && entry["service"] == "http://127.0.0.1:9876" {
				hooks++
			} else if entry["path"] == nil {
				catchalls++
			}
		}
	}
	if hooks != 1 || catchalls != 1 {
		t.Fatalf("expected 1 hook rule and 1 catchall panel rule, got hooks=%d catchalls=%d: %v", hooks, catchalls, after)
	}
}

// A foreign panelHost rule inserted between plan() and ensureRule() must cause
// ensureRule() to refuse without rollback deleting that foreign rule.
func TestNearbyExistingTunnelForeignRuleNotDeletedOnRollback(t *testing.T) {
	w := newNBWorld(t)
	foreign := map[string]any{"hostname": "panel.example.com", "service": "http://127.0.0.1:7777"}
	injected := false
	w.cf.After = func(method, path string) {
		if !injected && method == "POST" && strings.HasSuffix(path, "/subdomain") {
			injected = true
			w.cf.Lock()
			cfg := w.cf.Tunnels[nearbytest.ExistingID].Config
			cfg["ingress"] = append([]any{foreign}, cfg["ingress"].([]any)...)
			w.cf.Unlock()
		}
	}
	err := w.on()
	if err == nil || !strings.Contains(err.Error(), "不是本程序加的") {
		t.Fatalf("expected conflict error, got: %v", err)
	}
	found := false
	for _, rule := range onlyIngress(t, w) {
		entry := rule.(map[string]any)
		if entry["hostname"] == "panel.example.com" && entry["service"] == "http://127.0.0.1:7777" {
			found = true
		}
	}
	if !found {
		t.Fatalf("rollback deleted someone else's rule: %v", onlyIngress(t, w))
	}
}

// A concurrent edit to the existing Tunnel right after our PUT (or during the
// post-PUT Agent probe) must not be clobbered by writing back before.Config.
func TestNearbyExistingTunnelConcurrentEditNotClobbered(t *testing.T) {
	t.Run("before read-back", func(t *testing.T) {
		w := newNBWorld(t)
		theirs := map[string]any{"hostname": "blog.example.com", "service": "http://127.0.0.1:5555"}
		injected := false
		w.cf.After = func(method, path string) {
			if !injected && method == "PUT" && strings.Contains(path, nearbytest.ExistingID+"/configurations") {
				injected = true
				w.cf.Lock()
				cfg := w.cf.Tunnels[nearbytest.ExistingID].Config
				cfg["ingress"] = append([]any{theirs}, cfg["ingress"].([]any)...)
				w.cf.Unlock()
			}
		}
		err := w.on()
		if err == nil || !strings.Contains(err.Error(), "被别处改过") {
			t.Fatalf("expected concurrent-edit error, got: %v", err)
		}
		kept := false
		for _, rule := range onlyIngress(t, w) {
			if rule.(map[string]any)["hostname"] == "blog.example.com" {
				kept = true
			}
		}
		if !kept {
			t.Fatalf("restore clobbered concurrent edit: %v", onlyIngress(t, w))
		}
	})

	t.Run("during agent probe", func(t *testing.T) {
		w := newNBWorld(t)
		theirs := map[string]any{"hostname": "blog.example.com", "service": "http://127.0.0.1:5555"}
		injected := false
		w.agentDown = func() bool {
			w.cf.Lock()
			defer w.cf.Unlock()
			cfg := w.cf.Tunnels[nearbytest.ExistingID].Config
			ingress := cfg["ingress"].([]any)
			hasPanel := false
			for _, rule := range ingress {
				if rule.(map[string]any)["hostname"] == "panel.example.com" {
					hasPanel = true
				}
			}
			if hasPanel && !injected {
				injected = true
				cfg["ingress"] = append([]any{theirs}, ingress...)
			}
			return hasPanel
		}
		err := w.on()
		if err == nil || !strings.Contains(err.Error(), "被别处改过") {
			t.Fatalf("expected concurrent-edit error during probe, got: %v", err)
		}
		kept := false
		for _, rule := range onlyIngress(t, w) {
			if rule.(map[string]any)["hostname"] == "blog.example.com" {
				kept = true
			}
		}
		if !kept {
			t.Fatalf("restore after failed probe clobbered concurrent edit: %v", onlyIngress(t, w))
		}
	})
}

// Corrupt nearby/state on R2 must not block ha leave on the primary.
func TestNearbyGuardAllowsLeaveOnCorruptR2State(t *testing.T) {
	w := newNBWorld(t)
	if err := w.on(); err != nil {
		t.Fatalf("on: %v", err)
	}
	w.pair.(*ha.NearbyPairing).CorruptObject("nearby/state")
	w.primary.output.said.Reset()
	if err := (nearby.Hooks{Env: w.primary.env}).Guard(context.Background()); err != nil {
		t.Fatalf("Guard blocked ha leave on corrupt nearby/state: %v", err)
	}
	if !strings.Contains(w.primary.output.text(), "不阻止退出主备") {
		t.Errorf("expected warning in output, got: %s", w.primary.output.text())
	}
}

// Partial "off" where Worker deletion succeeded while route deletion failed
// must still delete the route by RouteID on retry.
func TestNearbyOffDropsRouteAfterWorkerDeleted(t *testing.T) {
	w := newNBWorld(t)
	before := w.cf.Snapshot()
	if err := w.on(); err != nil {
		t.Fatalf("on: %v", err)
	}
	w.cf.Denied["routes"] = true
	if err := w.off(false); err == nil {
		t.Fatal("expected partial off failure when routes permission is denied")
	}
	delete(w.cf.Denied, "routes")
	if err := w.off(false); err != nil {
		t.Fatalf("retry off: %v\n%s", err, w.primary.output.text())
	}
	w.nothingSetUp(before)
}
