package nearby

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"404-probe/internal/ha"
	"404-probe/internal/panelproto"
	"404-probe/internal/webdomain"
)

//go:embed worker/worker.mjs
var workerScript []byte

// workerVersion changes whenever the Worker's source does.
var workerVersion = func() string {
	sum := sha256.Sum256(workerScript)
	return hex.EncodeToString(sum[:6])
}()

const (
	skewLimit   = 10 * time.Second
	healthLimit = 4 * time.Minute // DNS, the standby's timer and the connector
	locateLimit = 100 * time.Second
	checkLimit  = 2 * time.Minute
)

// Options of on and off.
type Options struct {
	TokenFile string
	Local     bool // off without a token: stop this pair's programs only
}

type change struct {
	e       *Env
	p       *pair
	cf      *cloudflare
	record  *stored
	state   *State
	before  *State // as it was; nil when this run turned nearby access on
	lease   ha.Lease
	mark    string // in the comment of our DNS records
	rule    ruleChange
	ruleWhy string // why the existing tunnel is left alone
	undo    []func(context.Context) error
}

// On sets up the nearby panel, or repairs and updates one that is on. Run on
// the machine on duty. A failed run takes back what it did.
func (e *Env) On(ctx context.Context, o Options) (err error) {
	e.defaults()
	unlock, err := e.lock("command.lock", false)
	if err != nil {
		return err
	}
	defer unlock()
	p, err := e.pair()
	if err != nil {
		return err
	}
	lease, err := e.preflight(ctx, p)
	if err != nil {
		return err
	}
	state, etag, err := p.state(ctx)
	if err != nil {
		return err
	}
	c := &change{e: e, p: p, lease: lease, record: &stored{p, etag}}
	if state == nil {
		var random [4]byte
		_, _ = rand.Read(random[:])
		state = &State{Format: stateFormat, Owner: hex.EncodeToString(random[:])}
	} else if state.Active {
		c.before = state.clone()
		e.say("就近访问已经开着：这次补上缺的、更新变了的、清掉多余的。")
	}
	c.state, c.mark = state, "404-probe-nearby "+state.Owner
	agent, err := webdomain.ParsePublicOrigin(p.config.PublicOrigin, true)
	if err != nil {
		return errors.New("主备配置里没有面板的公网网址，先运行 404-probe-install ha status 检查主备")
	}

	panelHost, labels, err := e.ask(c, agent.Hostname())
	if err != nil {
		return err
	}
	token, err := e.token(o.TokenFile)
	if err != nil {
		return err
	}
	c.cf = &cloudflare{base: e.API, token: token, http: e.HTTP, pause: e.Pause}
	if err := c.plan(ctx, agent, panelHost, labels); err != nil {
		return err
	}
	answer, err := e.Console.Ask("确认开始吗？[y/N] ")
	if err != nil {
		return err
	}
	if !strings.EqualFold(strings.TrimSpace(answer), "y") {
		return errors.New("已取消，没有改动")
	}

	if err := c.run(ctx); err != nil {
		e.say("没有成功：%v", err)
		if failed := c.rollback(context.WithoutCancel(ctx)); failed != nil {
			return errors.Join(err, fmt.Errorf("撤销也没有全部完成（%w）。再运行一次 ha nearby on 会接着处理，或运行 ha nearby off 全部删掉", failed))
		}
		if c.before == nil {
			e.say("已经撤销这次新建和修改的东西。")
		} else {
			e.say("已经撤销这次的改动，之前开通的保持原样。")
		}
		return err
	}
	return nil
}

// preflight checks that the pair is in a state to be changed. It changes nothing.
func (e *Env) preflight(ctx context.Context, p *pair) (ha.Lease, error) {
	lease, _, err := p.store.Read(ctx)
	if err != nil {
		return lease, errors.New("读不到 R2 租约，检查网络后再试")
	}
	me := p.config.Node
	if lease.Holder != me || lease.Retired {
		return lease, errors.New("这台不是当班机。请到当班机上运行（404-probe-install ha status 能看到哪台当班）")
	}
	if status, err := e.Units.State(ctx, serverUnit); err != nil || !status.Active {
		return lease, errors.New("本机是当班机，但 Server 没有在运行，先检查主备（404-probe-install ha status）")
	}
	if lease.Standby == "" {
		return lease, errors.New("还没有备机。先用 404-probe-install ha join 加一台备机")
	}
	mine, err := p.store.Member(ctx, me)
	if err != nil {
		return lease, errors.New("读不到本机在 R2 上的状态（systemctl status 404-probe-ha）")
	}
	peer, err := p.store.Member(ctx, lease.Standby)
	if err != nil {
		return lease, errors.New("读不到备机的状态：确认备机开着、它的 404-probe-ha 服务在运行")
	}
	if e.Now().Sub(mine.Updated) > reportFresh {
		return lease, errors.New("本机的主备服务最近没有上报状态（systemctl status 404-probe-ha）")
	}
	// Both times are R2's, so neither machine's clock matters.
	age := e.Now().Sub(peer.Updated)
	if !mine.Stamp.IsZero() && !peer.Stamp.IsZero() {
		age = mine.Stamp.Sub(peer.Stamp)
	}
	if age > reportFresh {
		return lease, fmt.Errorf("备机不在线：最近一次上报是 %d 分钟前", int(age.Minutes()))
	}
	if peer.Version != e.Version {
		return lease, fmt.Errorf("两台版本不同（本机 %s，备机 %s），先把两台升到同一版本", e.Version, peer.Version)
	}
	skew, known := clockSkew(mine, peer)
	if !known {
		return lease, errors.New("量不出两台的时钟差（R2 没有给时间），请稍后再试")
	}
	if skew >= skewLimit {
		return lease, fmt.Errorf("两台时钟差了 %d 秒（要小于 %d 秒），在两台上用 timedatectl 检查时间同步", int(skew.Seconds()), int(skewLimit.Seconds()))
	}
	if _, err := e.cloudflared(ctx); err != nil {
		return lease, err
	}
	_, err = e.serverAddress(ctx)
	return lease, err
}

// clockSkew compares how far each machine's clock is from R2's.
func clockSkew(a, b ha.Member) (time.Duration, bool) {
	if a.Stamp.IsZero() || b.Stamp.IsZero() {
		return 0, false
	}
	return (a.Updated.Sub(a.Stamp) - b.Updated.Sub(b.Stamp)).Abs(), true
}

var hostName = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

// ask puts the three questions; the token is the third, asked after how to make
// it has been said.
func (e *Env) ask(c *change, agentHost string) (string, map[string]string, error) {
	state := c.state
	current := ""
	if state.PanelOrigin != "" {
		current = hostOf(state.PanelOrigin)
	}
	var panelHost string
	for attempt := 0; ; attempt++ {
		prompt := "面板新网址（例如 panel.example.com）："
		if current != "" {
			prompt = "面板网址（回车沿用 " + current + "）："
		}
		answer, err := e.Console.Ask(prompt)
		if err != nil {
			return "", nil, err
		}
		answer = strings.ToLower(strings.Trim(strings.TrimPrefix(strings.TrimSpace(answer), "https://"), "/"))
		if answer == "" {
			answer = current
		}
		problem := ""
		switch {
		case !hostName.MatchString(answer):
			problem = "请只填域名，例如 panel.example.com"
		case answer == strings.ToLower(agentHost):
			problem = "必须和现在的网址 " + agentHost + " 不一样"
		case current != "" && answer != current && state.made():
			problem = "要换面板网址，先运行 404-probe-install ha nearby off，再运行 on"
		}
		if problem == "" {
			panelHost = answer
			break
		}
		e.say("%s", problem)
		if attempt >= 2 {
			return "", nil, errors.New("面板网址没有填对，没有改动")
		}
	}
	labels := map[string]string{}
	for i, id := range []string{c.lease.Holder, c.lease.Standby} {
		label := ha.ShortName(id)
		if i == 1 && ha.ShortName(c.lease.Holder) == label {
			label = id
		}
		if node := state.node(id); node != nil {
			label = node.Label
		}
		which := []string{"本机（当班机）", "备机"}[i]
		answer, err := e.Console.Ask(fmt.Sprintf("%s在面板上显示的名字（回车用「%s」，可以写中文，例如 洛杉矶）：", which, label))
		if err != nil {
			return "", nil, err
		}
		if answer = strings.TrimSpace(answer); answer != "" {
			label = answer
		}
		if len(label) > 64 || strings.ContainsFunc(label, unicode.IsControl) {
			return "", nil, errors.New("名字太长（最多 20 个汉字）或含有控制字符")
		}
		labels[id] = label
	}
	return panelHost, labels, nil
}

// tokenLink opens Cloudflare's page with the permissions it can fill in.
func tokenLink() string {
	keys := `[{"key":"argotunnel","type":"edit"},{"key":"workers_scripts","type":"edit"},{"key":"workers_routes","type":"edit"},{"key":"dns","type":"edit"},{"key":"zone","type":"read"}]`
	return "https://dash.cloudflare.com/profile/api-tokens?permissionGroupKeys=" + url.QueryEscape(keys) +
		"&accountId=*&zoneId=all&name=404-probe-nearby"
}

// link wraps an address so that a terminal opens all of it, however many lines
// it takes. Terminals without this show the address as it is.
func (e *Env) link(address string) string {
	if !e.Links {
		return address
	}
	return "\x1b]8;;" + address + "\x1b\\" + address + "\x1b]8;;\x1b\\"
}

var tokenText = regexp.MustCompile(`^[A-Za-z0-9_.-]{20,512}$`)

// token reads the Cloudflare token. It stays in memory only.
func (e *Env) token(file string) (string, error) {
	var token string
	if file != "" {
		info, err := os.Lstat(file)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
			return "", errors.New("读不到令牌文件")
		}
		if runtime.GOOS != "windows" && info.Mode().Perm()&0177 != 0 {
			return "", errors.New("令牌文件的权限必须是 0600（chmod 600 " + file + "）")
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return "", errors.New("读不到令牌文件")
		}
		token = strings.TrimSpace(string(data))
	} else {
		e.say("")
		e.say("需要一个 Cloudflare 令牌（只在这次命令里用，不会保存）：")
		e.say("1. 浏览器打开下面这个链接（点开是空白页，就把整段链接选中，复制到地址栏）：")
		e.say("%s", e.link(tokenLink()))
		e.say("2. 页面上应该已经有这五项，缺了再点「添加更多」手动加上：")
		for _, permission := range []string{permTunnel, permWorkers, permDNS, permRoutes, permZone} {
			e.say("     %s", permission)
		}
		e.say("3. 「账户资源」只选这个账户，「区域资源」只选这个域名（默认是全部，要改一下）。")
		e.say("4. 点创建，复制出现的令牌。")
		var err error
		if token, err = e.Console.Secret("粘贴令牌（输入时不显示），然后回车："); err != nil {
			return "", err
		}
		token = strings.TrimSpace(token)
	}
	if !tokenText.MatchString(token) {
		return "", errors.New("这不像一个 Cloudflare 令牌，请复制完整后重试")
	}
	return token, nil
}

// findZone is the zone of this account that the Agent address is in.
func findZone(ctx context.Context, cf *cloudflare, host string) (zone, error) {
	labels := strings.Split(strings.ToLower(host), ".")
	for i := 0; i+1 < len(labels); i++ {
		found, ok, err := cf.zone(ctx, strings.Join(labels[i:], "."))
		if err != nil {
			return zone{}, err
		}
		if ok {
			return found, nil
		}
	}
	return zone{}, fmt.Errorf("这个令牌看不到 %s 所在的域名：确认创建令牌时选的是它，而且它在这个账户里", host)
}

var notLabel = regexp.MustCompile(`[^a-z0-9]+`)

// backendHost names a machine's backend address after the first label of the
// panel address: one label under the zone, so that its certificate covers it.
func backendHost(first, zoneName, node string, taken map[string]bool) string {
	short := strings.Trim(notLabel.ReplaceAllString(strings.ToLower(ha.ShortName(node)), "-"), "-")
	if short == "" {
		short = "node"
	}
	for extra := 1; ; extra++ {
		label := first + "-" + short
		if extra > 1 {
			label += "-" + strconv.Itoa(extra)
		}
		if len(label) > 63 {
			label = strings.TrimRight(label[:60], "-") + "-" + strconv.Itoa(extra)
		}
		if host := label + "." + zoneName; !taken[host] {
			taken[host] = true
			return host
		}
	}
}

// plan finds out what there is, refuses what is not ours, fills in what is to
// be made and says it.
func (c *change) plan(ctx context.Context, agent *url.URL, panelHost string, labels map[string]string) error {
	e, state := c.e, c.state
	agentHost := strings.ToLower(agent.Hostname())
	found, err := findZone(ctx, c.cf, agentHost)
	if err != nil {
		return err
	}
	zoneName := strings.ToLower(found.Name)
	first, under := strings.CutSuffix(panelHost, "."+zoneName)
	if !under || first == "" || strings.Contains(first, ".") {
		return fmt.Errorf("面板网址必须是 %s 下的一级子域名（例如 panel.%s），否则没有证书", zoneName, zoneName)
	}
	if state.made() && (state.Zone != found.ID || state.Account != found.Account.ID) {
		return errors.New("这个令牌对应的账户或域名和上次开通时不一样。先运行 ha nearby off 清掉上次的")
	}
	state.Account, state.Zone, state.ZoneName = found.Account.ID, found.ID, zoneName
	state.PanelOrigin = "https://" + panelHost
	state.AgentOrigin = c.p.config.PublicOrigin

	// New panel and backend names are dialed via agentHost's Cloudflare edge
	// (panelproto.EdgeTransport), which requires agentHost to be proxied.
	if records, err := c.cf.records(ctx, state.Zone, agentHost); err != nil {
		return err
	} else if len(records) > 0 && !slices.ContainsFunc(records, func(r record) bool { return r.Proxied }) {
		return fmt.Errorf("原网址 %s 在 Cloudflare DNS 里没有开启代理（小云朵），就近访问需要原网址走 Cloudflare 代理", agentHost)
	}

	taken := map[string]bool{panelHost: true, agentHost: true}
	for _, n := range state.Nodes {
		taken[n.Host] = true
	}
	var nodes []Node
	for _, id := range []string{c.lease.Holder, c.lease.Standby} {
		node := Node{ID: id, Label: labels[id]}
		if old := state.node(id); old != nil {
			node = *old
			node.Label = labels[id]
		} else {
			node.Host = backendHost(first, zoneName, id, taken)
			node.TunnelName = "404-probe-panel-" + state.Owner + "-" + strings.TrimPrefix(strings.TrimSuffix(node.Host, "."+zoneName), first+"-")
		}
		nodes = append(nodes, node)
	}
	// A replaced standby stays listed until its things are deleted at the end.
	for _, old := range state.Nodes {
		if old.ID != c.lease.Holder && old.ID != c.lease.Standby {
			nodes = append(nodes, old)
		}
	}
	state.Nodes = nodes

	// Nothing that someone else made is written over.
	conflict := func(host, id string) error {
		records, err := c.cf.records(ctx, state.Zone, host)
		if err != nil {
			return err
		}
		for _, r := range records {
			if r.Comment != c.mark && (id == "" || r.ID != id) {
				return fmt.Errorf("DNS 里 %s 已经有一条 %s 记录，不是本程序建的。换一个面板网址，或先到 Cloudflare 删掉那条记录", host, r.Type)
			}
		}
		return nil
	}
	if err := conflict(panelHost, state.PanelRecordID); err != nil {
		return err
	}
	for _, n := range state.Nodes[:2] {
		if err := conflict(n.Host, n.RecordID); err != nil {
			return err
		}
	}
	workerName := "404-probe-nearby-" + state.Owner
	routes, err := c.cf.routes(ctx, state.Zone)
	if err != nil {
		return err
	}
	for _, r := range routes {
		stripped := strings.TrimPrefix(strings.TrimPrefix(r.Pattern, "https://"), "http://")
		if pattern, _, _ := strings.Cut(stripped, "/"); strings.EqualFold(pattern, panelHost) && r.Script != workerName {
			return fmt.Errorf("Workers 路由里已经有 %s（指向 %s），不是本程序建的。换一个面板网址，或先删掉它", r.Pattern, firstNonEmpty(r.Script, "无"))
		}
	}
	if vars, exists, err := c.cf.worker(ctx, state.Account, workerName); err != nil {
		return err
	} else if exists && vars["OWNER"] != state.Owner {
		return fmt.Errorf("账户里已经有一个叫 %s 的 Worker，不是本程序建的", workerName)
	}

	// The existing tunnel.
	setup := &ha.Setup{Paths: e.Paths, Units: e.Units}
	tunnelID, withToken, err := setup.TunnelIdentity(ctx)
	if err != nil {
		return errors.New("读不到现有的 cloudflared 服务")
	}
	if state.RuleAdded && state.ExistingTunnel != "" && tunnelID != state.ExistingTunnel {
		return errors.New("现有的 Tunnel 换过了。先运行 ha nearby off，再运行 on")
	}
	state.ExistingTunnel = tunnelID
	c.rule = ruleChange{account: state.Account, tunnel: tunnelID, agentHost: agentHost, panelHost: panelHost,
		agentOrigin: state.AgentOrigin, ours: state.RuleAdded}
	switch {
	case tunnelID == "":
		c.ruleWhy = "认不出现有的 Tunnel"
	case !withToken:
		c.ruleWhy = "现有的 Tunnel 是用本机配置文件管理的"
	default:
		current, err := c.cf.tunnelConfig(ctx, state.Account, tunnelID)
		if notFound(err) {
			c.ruleWhy = "现有的 Tunnel 不在这个账户里"
		} else if err != nil {
			return err
		} else if _, _, err := c.rule.withRule(current); errors.Is(err, errSkipRule) {
			c.ruleWhy = strings.TrimPrefix(err.Error(), errSkipRule.Error()+"：")
		} else if err != nil {
			return err
		}
	}

	e.say("")
	e.say("将要做下面这些（都在域名 %s 下）：", zoneName)
	for _, n := range state.Nodes[:2] {
		e.say("  「%s」：后台 Tunnel %s 和后台网址 %s", n.Label, n.TunnelName, n.Host)
	}
	e.say("  Worker %s（不开 workers.dev 和预览地址）", workerName)
	e.say("  面板网址 %s 的 DNS 记录和 Worker 路由", panelHost)
	if c.ruleWhy == "" {
		e.say("  现有的 Tunnel：加一条 %s 的入口，其他内容不变（改之前先在本机存一份）", panelHost)
	} else {
		e.say("  现有的 Tunnel 不改（%s）：免费额度用完那天面板网址会打不开，可以用原网址 %s", c.ruleWhy, state.AgentOrigin)
	}
	for _, n := range state.Nodes[2:] {
		e.say("  清掉已经换下的「%s」的后台 Tunnel 和网址 %s", n.Label, n.Host)
	}
	e.say("  两台机器：装面板程序和后台连接器")
	if server, err := e.serverAddress(ctx); err == nil {
		if has, err := e.serverHasPanel(ctx, server, c.p); err == nil && !has {
			e.say("  本机的 Server 会重启一次，面板会停几秒")
		}
	}
	e.say("")
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func (c *change) save(ctx context.Context) error { return c.record.save(ctx, c.state) }

func (c *change) later(undo func(context.Context) error) { c.undo = append(c.undo, undo) }

// run makes everything, in an order that leaves the existing panel alone as
// long as possible.
func (c *change) run(ctx context.Context) error {
	e, state := c.e, c.state
	// Nothing on this machine may look up the names made below.
	e.reach(state)
	if c.before == nil {
		state.Active = false
	}
	// The owner mark is on record before anything carries it.
	if err := c.save(ctx); err != nil {
		return err
	}
	for i := range state.Nodes[:2] {
		node := &state.Nodes[i]
		e.say("→ 「%s」的后台 Tunnel", node.Label)
		if err := c.ensureTunnel(ctx, node); err != nil {
			return err
		}
		e.say("→ 后台网址 %s", node.Host)
		if err := c.ensureRecord(ctx, node.Host, node.TunnelID+".cfargotunnel.com", "CNAME", &node.RecordID); err != nil {
			return err
		}
	}
	e.say("→ Worker")
	if err := c.ensureWorker(ctx); err != nil {
		return err
	}
	if c.ruleWhy == "" {
		e.say("→ 现有 Tunnel 加入口")
		if err := c.ensureRule(ctx); err != nil {
			return err
		}
	}
	e.say("→ 面板网址 %s", hostOf(state.PanelOrigin))
	kind, content := "CNAME", state.ExistingTunnel+".cfargotunnel.com"
	if state.ExistingTunnel == "" {
		kind, content = "AAAA", "100::" // a placeholder; the route answers
	}
	if err := c.ensureRecord(ctx, hostOf(state.PanelOrigin), content, kind, &state.PanelRecordID); err != nil {
		return err
	}
	e.say("→ Worker 路由")
	if err := c.ensureRoute(ctx); err != nil {
		return err
	}

	e.say("→ 装本机的面板程序和连接器（备机会在一分钟内自己装好）")
	if err := c.activate(ctx); err != nil {
		return err
	}
	e.say("→ 等两个后台网址能打开（通常一两分钟）")
	// Asking before the new records are there would be remembered for long.
	e.Pause(ctx, 10*time.Second)
	for _, node := range state.Nodes[:2] {
		if err := c.awaitBackend(ctx, node); err != nil {
			return err
		}
	}
	e.say("→ 确认两台在哪里")
	if err := c.locate(ctx); err != nil {
		return err
	}
	e.say("→ 自检")
	if err := c.check(ctx); err != nil {
		return err
	}
	// Everything works from here on: nothing below takes it back.
	c.sweep(ctx)
	if err := c.save(context.WithoutCancel(ctx)); err != nil {
		e.say("提示：%v（再运行一次 ha nearby on 即可补记）", err)
	}
	e.cacheState(state)
	// Both machines report from here on; a problem now shows in "status".
	if err := e.syncNow(ctx, c.p); err != nil {
		e.say("提示：%v（稍后用 ha nearby status 看一下）", err)
	}
	e.say("")
	e.say("就近访问已经开通，面板网址：%s", state.PanelOrigin)
	if c.ruleWhy != "" {
		e.say("注意：现有 Tunnel 没有改（%s）。免费额度用完那天面板网址会打不开，用原网址 %s。", c.ruleWhy, state.AgentOrigin)
	}
	if !state.RouteFailOpen {
		e.say("还要手动做一步（让免费额度用完时仍能打开）：Cloudflare 网页 → 账户的 Workers 和 Pages → %s → 设置 → 域和路由 → 路由 %s/* 右边的编辑 → 「请求数超限时的行为」选「失败时开放（继续）」→ 保存。",
			state.WorkerName, hostOf(state.PanelOrigin))
	}
	e.say("现在可以删掉这个 Cloudflare 令牌（以后再运行 on 或 off 时重新建一个）。")
	return nil
}

// createChecked repeats an unclear creation only after looking for its result.
func createChecked[T any](ctx context.Context, create func() (T, error), find func() (T, bool, error)) (T, error) {
	for attempt := 0; ; attempt++ {
		made, err := create()
		if !errors.Is(err, errUncertain) || ctx.Err() != nil {
			return made, err
		}
		found, ok, findErr := find()
		if findErr != nil {
			return made, err
		}
		if ok {
			return found, nil
		}
		if attempt == 1 {
			return made, err
		}
	}
}

func (c *change) ensureTunnel(ctx context.Context, node *Node) error {
	state := c.state
	found, err := c.cf.tunnels(ctx, state.Account, node.TunnelName)
	if err != nil {
		return err
	}
	exists := false
	for _, t := range found {
		exists = exists || t.ID == node.TunnelID
	}
	if !exists {
		// The name carries our random mark, so one found by it is from a run
		// that was cut off.
		if len(found) == 0 {
			name := node.TunnelName
			c.later(func(ctx context.Context) error {
				made, err := c.cf.tunnels(ctx, state.Account, name)
				if err != nil {
					return err
				}
				for _, t := range made {
					if err := c.deleteTunnel(ctx, t.ID); err != nil {
						return err
					}
				}
				for i := range state.Nodes {
					if state.Nodes[i].TunnelName == name {
						state.Nodes[i].TunnelID, state.Nodes[i].TunnelToken = "", ""
					}
				}
				return nil
			})
			made, err := createChecked(ctx, func() (tunnel, error) { return c.cf.createTunnel(ctx, state.Account, name) },
				func() (tunnel, bool, error) {
					again, err := c.cf.tunnels(ctx, state.Account, name)
					if err != nil || len(again) == 0 {
						return tunnel{}, false, err
					}
					return again[0], true, nil
				})
			if err != nil {
				return err
			}
			found = []tunnel{made}
		}
		node.TunnelID = found[0].ID
		if err := c.save(ctx); err != nil {
			return err
		}
	}
	want := map[string]any{"ingress": []any{
		map[string]any{"hostname": node.Host, "service": "http://127.0.0.1:" + panelPort},
		map[string]any{"service": "http_status:404"},
	}}
	current, err := c.cf.tunnelConfig(ctx, state.Account, node.TunnelID)
	if err != nil && !notFound(err) {
		return err
	}
	if err != nil || !holds(any(current.Config), any(want)) {
		err := c.cf.putTunnelConfig(ctx, state.Account, node.TunnelID, want)
		if errors.Is(err, errUncertain) {
			if current, readErr := c.cf.tunnelConfig(ctx, state.Account, node.TunnelID); readErr != nil || !holds(any(current.Config), any(want)) {
				err = c.cf.putTunnelConfig(ctx, state.Account, node.TunnelID, want)
			} else {
				err = nil
			}
		}
		if err != nil {
			return err
		}
	}
	token, err := c.cf.tunnelToken(ctx, state.Account, node.TunnelID)
	if err != nil {
		return err
	}
	node.TunnelToken = token
	return c.save(ctx)
}

// deleteTunnel waits out a connector that has not stopped yet.
func (c *change) deleteTunnel(ctx context.Context, id string) error {
	var err error
	for attempt := range 10 {
		if attempt > 0 && !c.e.Pause(ctx, 10*time.Second) {
			break
		}
		if err = c.cf.deleteTunnel(ctx, c.state.Account, id); err == nil {
			return nil
		}
		var api *apiError
		if errors.As(err, &api) && (api.status == http.StatusUnauthorized || api.status == http.StatusForbidden) {
			break
		}
	}
	return err
}

func (c *change) ours(r record, id string) bool { return r.Comment == c.mark || id != "" && r.ID == id }

// ensureRecord makes or corrects our proxied record at host.
func (c *change) ensureRecord(ctx context.Context, host, content, kind string, id *string) error {
	zoneID := c.state.Zone
	want := record{Type: kind, Name: host, Content: content, Proxied: true, Comment: c.mark, TTL: 1}
	find := func() (record, bool, error) {
		records, err := c.cf.records(ctx, zoneID, host)
		if err != nil {
			return record{}, false, err
		}
		for _, r := range records {
			if !c.ours(r, *id) {
				return record{}, false, fmt.Errorf("DNS 里 %s 已经有一条不是本程序建的记录", host)
			}
		}
		if len(records) == 0 {
			return record{}, false, nil
		}
		return records[0], true, nil
	}
	same := func(r record) bool {
		return r.Type == want.Type && strings.EqualFold(r.Content, want.Content) && r.Proxied && r.Comment == want.Comment
	}
	current, found, err := find()
	if err != nil {
		return err
	}
	switch {
	case !found:
		c.later(func(ctx context.Context) error {
			records, err := c.cf.records(ctx, zoneID, host)
			if err != nil {
				return err
			}
			for _, r := range records {
				if r.Comment == c.mark {
					if err := c.cf.deleteRecord(ctx, zoneID, r.ID); err != nil {
						return err
					}
				}
			}
			*id = ""
			return nil
		})
		made, err := createChecked(ctx, func() (record, error) { return c.cf.createRecord(ctx, zoneID, want) }, find)
		if err != nil {
			return err
		}
		*id = made.ID
	case !same(current):
		old := current
		c.later(func(ctx context.Context) error { return c.cf.updateRecord(ctx, zoneID, old.ID, old) })
		err := c.cf.updateRecord(ctx, zoneID, current.ID, want)
		if errors.Is(err, errUncertain) {
			if now, found, readErr := find(); readErr == nil && found && same(now) {
				err = nil
			}
		}
		if err != nil {
			return err
		}
		*id = current.ID
	default:
		*id = current.ID
	}
	return c.save(ctx)
}

type replica struct {
	Node string   `json:"node"`
	URL  string   `json:"url"`
	Lat  *float64 `json:"lat,omitempty"`
	Lon  *float64 `json:"lon,omitempty"`
}

// bindings of the Worker for the two machines of a state.
func (c *change) bindings(state *State) []binding {
	replicas := []replica{}
	for _, n := range state.Nodes[:min(2, len(state.Nodes))] {
		r := replica{Node: n.ID, URL: "https://" + n.Host}
		if n.Location != nil {
			r.Lat, r.Lon = &n.Location.Latitude, &n.Location.Longitude
		}
		replicas = append(replicas, r)
	}
	list, _ := json.Marshal(replicas)
	return []binding{
		{Type: "secret_text", Name: "WORKER_KEY", Text: c.p.workerKey()},
		{Type: "plain_text", Name: "REPLICAS", Text: string(list)},
		{Type: "plain_text", Name: "AGENT_ORIGIN", Text: state.AgentOrigin},
		{Type: "plain_text", Name: "VERSION", Text: workerVersion},
		{Type: "plain_text", Name: "OWNER", Text: state.Owner},
	}
}

// upload puts the Worker and confirms an unclear upload by its variables.
func (c *change) upload(ctx context.Context, name string, bindings []binding) error {
	want := map[string]string{}
	for _, b := range bindings {
		if b.Type == "plain_text" {
			want[b.Name] = b.Text
		}
	}
	err := c.cf.uploadWorker(ctx, c.state.Account, name, workerScript, bindings)
	if errors.Is(err, errUncertain) && ctx.Err() == nil {
		vars, found, readErr := c.cf.worker(ctx, c.state.Account, name)
		same := readErr == nil && found
		for key, value := range want {
			same = same && vars[key] == value
		}
		if same {
			return nil
		}
		err = c.cf.uploadWorker(ctx, c.state.Account, name, workerScript, bindings)
	}
	return err
}

func (c *change) ensureWorker(ctx context.Context) error {
	state := c.state
	name := "404-probe-nearby-" + state.Owner
	vars, found, err := c.cf.worker(ctx, state.Account, name)
	if err != nil {
		return err
	}
	if found && vars["OWNER"] != state.Owner {
		return fmt.Errorf("账户里已经有一个叫 %s 的 Worker，不是本程序建的", name)
	}
	if !found {
		c.later(func(ctx context.Context) error {
			if err := c.cf.deleteWorker(ctx, state.Account, name); err != nil {
				return err
			}
			state.WorkerName, state.WorkerVersion = "", ""
			return nil
		})
	} else if c.before != nil {
		before := c.before
		c.later(func(ctx context.Context) error {
			if err := c.upload(ctx, name, c.bindings(before)); err != nil {
				return err
			}
			state.WorkerVersion = before.WorkerVersion
			return nil
		})
	}
	if err := c.upload(ctx, name, c.bindings(state)); err != nil {
		return err
	}
	state.WorkerName, state.WorkerVersion = name, workerVersion
	err = c.cf.hideWorker(ctx, state.Account, name)
	if errors.Is(err, errUncertain) {
		err = c.cf.hideWorker(ctx, state.Account, name)
	}
	if err != nil {
		return err
	}
	return c.save(ctx)
}

func (c *change) ensureRule(ctx context.Context) error {
	state := c.state
	added := state.RuleAdded
	rule := c.rule
	rule.ours = added
	wrote := false
	err := c.e.editTunnel(ctx, c.cf, rule, rule.withRule, func(ctx context.Context) error {
		wrote = true
		if !added {
			c.later(func(ctx context.Context) error { return c.removeRule(ctx) })
		}
		// On record right before PUT: a rule we actually attempt to write must
		// be known as ours after a cut, while a pre-write refusal never marks
		// someone else's rule as ours.
		state.RuleAdded = true
		return c.save(ctx)
	})
	if errors.Is(err, errSkipRule) {
		state.RuleAdded = added
		c.ruleWhy = strings.TrimPrefix(err.Error(), errSkipRule.Error()+"：")
		c.e.say("  跳过：%s", c.ruleWhy)
		return c.save(ctx)
	}
	if err != nil && !added && wrote {
		// Unless the tunnel still holds it, there is nothing of ours to take back.
		if current, readErr := c.cf.tunnelConfig(ctx, rule.account, rule.tunnel); readErr == nil {
			if _, present := rule.withoutRule(current); !present {
				state.RuleAdded = false
			}
		}
	}
	return err
}

func (c *change) removeRule(ctx context.Context) error {
	state := c.state
	if !state.RuleAdded {
		return nil
	}
	rule := c.rule
	err := c.e.editTunnel(ctx, c.cf, rule, func(current tunnelConfig) (map[string]any, bool, error) {
		next, changed := rule.withoutRule(current)
		return next, changed, nil
	}, nil)
	if err != nil && !errors.Is(err, errSkipRule) {
		return err
	}
	state.RuleAdded = false
	return nil
}

func (c *change) ensureRoute(ctx context.Context) error {
	state := c.state
	pattern := hostOf(state.PanelOrigin) + "/*"
	find := func() (route, bool, error) {
		routes, err := c.cf.routes(ctx, state.Zone)
		if err != nil {
			return route{}, false, err
		}
		for _, r := range routes {
			if strings.EqualFold(r.Pattern, pattern) {
				if r.Script != state.WorkerName {
					return route{}, false, fmt.Errorf("Workers 路由 %s 已经指向别的 Worker", pattern)
				}
				return r, true, nil
			}
		}
		return route{}, false, nil
	}
	current, found, err := find()
	if err != nil {
		return err
	}
	open := true
	want := route{Pattern: pattern, Script: state.WorkerName, FailOpen: &open}
	if !found {
		c.later(func(ctx context.Context) error {
			made, found, err := find()
			if err != nil || !found {
				return err
			}
			if err := c.cf.deleteRoute(ctx, state.Zone, made.ID); err != nil {
				return err
			}
			state.RouteID, state.RouteFailOpen = "", false
			return nil
		})
		current, err = createChecked(ctx, func() (route, error) {
			made, err := c.cf.createRoute(ctx, state.Zone, want)
			var api *apiError
			if errors.As(err, &api) && api.status == http.StatusBadRequest {
				// Cloudflare only documents this setting in its answers.
				made, err = c.cf.createRoute(ctx, state.Zone, route{Pattern: pattern, Script: state.WorkerName})
			}
			return made, err
		}, find)
		if err != nil {
			return err
		}
	} else if current.FailOpen == nil || !*current.FailOpen {
		// Best effort; what counts is what reads back.
		_ = c.cf.updateRoute(ctx, state.Zone, current.ID, want)
	}
	state.RouteID = current.ID
	now, found, err := find()
	if err != nil {
		return err
	}
	if !found {
		return errors.New("Worker 路由没有建上")
	}
	state.RouteID = now.ID
	state.RouteFailOpen = now.FailOpen != nil && *now.FailOpen
	return c.save(ctx)
}

// activate tells both machines to run the panel program, and does it here.
func (c *change) activate(ctx context.Context) error {
	e, state := c.e, c.state
	c.later(func(ctx context.Context) error {
		if c.before != nil {
			return nil // it stays on; rollback restores what it was
		}
		state.Active = false
		if err := c.save(ctx); err != nil {
			return err
		}
		return e.syncNow(ctx, c.p)
	})
	state.Active = true
	if err := c.save(ctx); err != nil {
		return err
	}
	e.cacheState(state)
	unlock, err := e.lock("sync.lock", true)
	if err != nil {
		return err
	}
	defer unlock()
	node := state.node(c.p.config.Node)
	if err := e.apply(ctx, state, node, c.p); err != nil {
		return err
	}
	return e.enableServer(ctx, c.p, true)
}

func (c *change) awaitBackend(ctx context.Context, node Node) error {
	e := c.e
	last := ""
	if e.wait(ctx, healthLimit, func() bool {
		status, header, _, err := e.get(ctx, "https://"+node.Host+"/healthz", c.p.workerKey())
		switch {
		case err != nil:
			last = unreachable(err)
		case status != http.StatusNoContent:
			last = answered(status, header)
		case header.Get(panelproto.HeaderNode) != node.ID:
			last = "答复的是另一台机器"
		default:
			return true
		}
		return false
	}) {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	why := "在那台上运行 systemctl status 404-probe-nearby.timer 404-probe-panel 404-probe-panel-tunnel 看一下"
	if report, ok := c.p.report(ctx, node.ID); ok && report.Problem != "" {
		why = report.Problem
	}
	return fmt.Errorf("「%s」的后台网址 https://%s 一直打不开（最后一次：%s）：%s", node.Label, node.Host, last, why)
}

// locate takes each machine's position from its own panel program or the console.
func (c *change) locate(ctx context.Context) error {
	state := c.state
	for i := range state.Nodes[:2] {
		if err := c.locateNode(ctx, &state.Nodes[i]); err != nil {
			return err
		}
	}
	if err := c.save(ctx); err != nil {
		return err
	}
	return c.upload(ctx, state.WorkerName, c.bindings(state))
}

func (c *change) locateNode(ctx context.Context, node *Node) error {
	e := c.e
	var prompt string
	if node.Location != nil && node.Location.Manual {
		prompt = fmt.Sprintf("  「%s」：用的是你填过的位置（%.2f,%.2f）。回车沿用，要改请输入「纬度,经度」：",
			node.Label, node.Location.Latitude, node.Location.Longitude)
	} else {
		var seen *Location
		e.wait(ctx, locateLimit, func() bool {
			info, ok := e.info(ctx, "https://"+node.Host, c.p)
			if ok && info.Location != nil {
				seen = &Location{Location: *info.Location}
			}
			return seen != nil
		})
		if err := ctx.Err(); err != nil {
			return err
		}
		if seen != nil {
			node.Location = seen
			name := firstNonEmpty(seen.City, seen.Country, fmt.Sprintf("%.2f,%.2f", seen.Latitude, seen.Longitude))
			e.say("  %s：%s（自动识别）\n", node.Label, name)
			return nil
		}
		prompt = fmt.Sprintf("  「%s」：没有自动查到位置。请输入「纬度,经度」（例如 34.05,-118.24），直接回车先跳过：", node.Label)
	}
	for attempt := 0; ; attempt++ {
		answer, err := e.Console.Ask(prompt)
		if err != nil {
			return err
		}
		if strings.TrimSpace(answer) == "" {
			return nil
		}
		typed, err := parseLocation(answer)
		if err == nil {
			node.Location = typed
			return nil
		}
		e.say("%v", err)
		if attempt >= 2 {
			return err
		}
	}
}

func parseLocation(text string) (*Location, error) {
	latitude, longitude, found := strings.Cut(strings.ReplaceAll(text, "，", ","), ",")
	a, errA := strconv.ParseFloat(strings.TrimSpace(latitude), 64)
	b, errB := strconv.ParseFloat(strings.TrimSpace(longitude), 64)
	if !found || errA != nil || errB != nil || !(math.Abs(a) <= 90) || !(math.Abs(b) <= 180) {
		return nil, errors.New("请按「纬度,经度」填两个数字，例如 34.05,-118.24（南纬、西经是负数）")
	}
	location := &Location{Manual: true}
	location.Latitude, location.Longitude = a, b
	return location, nil
}

// distanceKm is the Worker's own measure.
func distanceKm(lat1, lon1, lat2, lon2 float64) float64 {
	const rad = math.Pi / 180
	a := math.Pow(math.Sin((lat2-lat1)*rad/2), 2) + math.Cos(lat1*rad)*math.Cos(lat2*rad)*math.Pow(math.Sin((lon2-lon1)*rad/2), 2)
	return 2 * 6371 * math.Asin(math.Sqrt(a))
}

// check looks at the whole path once, as a visitor and as each machine.
func (c *change) check(ctx context.Context) error {
	e, state := c.e, c.state
	// step repeats a look until it finds nothing wrong, and says the last thing that was.
	step := func(what string, limit time.Duration, look func() string) error {
		last := ""
		if e.wait(ctx, limit, func() bool { last = look(); return last == "" }) {
			e.say("  ✓ %s", what)
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("自检没有通过：%s（最后一次：%s）", what, last)
	}
	// wrong says how an answer differs from the status wanted, from the panel
	// program when panel is set.
	wrong := func(address, key string, status int, panel bool) string {
		got, header, _, err := e.get(ctx, address, key)
		if err != nil {
			return unreachable(err)
		}
		if got != status || panel && header.Get(panelproto.HeaderNode) == "" {
			return answered(got, header)
		}
		return ""
	}
	if err := step("经面板网址能打开登录页", checkLimit, func() string {
		return wrong(state.PanelOrigin+"/login", "", http.StatusOK, true)
	}); err != nil {
		return err
	}
	for _, node := range state.Nodes[:2] {
		if err := step("「"+node.Label+"」的后台网址带密钥能通、不带密钥被拒绝", checkLimit, func() string {
			if problem := wrong("https://"+node.Host+"/healthz", c.p.workerKey(), http.StatusNoContent, false); problem != "" {
				return "带密钥时" + problem
			}
			if problem := wrong("https://"+node.Host+"/healthz", "", http.StatusForbidden, false); problem != "" {
				return "不带密钥时" + problem
			}
			return ""
		}); err != nil {
			return err
		}
	}
	// The Worker measures from this machine, so it should pick the nearest to it.
	want := map[string]bool{state.Nodes[0].ID: true, state.Nodes[1].ID: true}
	if info, ok := e.localInfo(ctx, c.p); ok && info.Location != nil && state.Nodes[0].Location != nil && state.Nodes[1].Location != nil {
		far := func(n Node) float64 {
			return distanceKm(info.Location.Latitude, info.Location.Longitude, n.Location.Latitude, n.Location.Longitude)
		}
		a, b := far(state.Nodes[0]), far(state.Nodes[1])
		if math.Abs(a-b) > 200 {
			farther := state.Nodes[0].ID
			if b > a {
				farther = state.Nodes[1].ID
			}
			delete(want, farther)
		}
	}
	if err := step("Worker 选中的机器正确", checkLimit, func() string {
		status, header, _, err := e.get(ctx, state.PanelOrigin+"/healthz", "")
		if err != nil {
			return unreachable(err)
		}
		chosen := header.Get(panelproto.HeaderNode)
		switch {
		case status != http.StatusNoContent || chosen == "":
			return answered(status, header)
		case want[chosen]:
			return ""
		case state.node(chosen) != nil:
			return "选中了较远的「" + state.node(chosen).Label + "」"
		}
		return "选中了不认识的机器"
	}); err != nil {
		return err
	}
	return step("原网址访问正常", 30*time.Second, func() string {
		return wrong(state.AgentOrigin+"/api/v1/ha/ping", "", http.StatusOK, false)
	})
}

// sweep deletes what belonged to machines that left the pair.
func (c *change) sweep(ctx context.Context) {
	state := c.state
	kept := state.Nodes[:2:2]
	for _, old := range state.Nodes[2:] {
		var err error
		if old.RecordID != "" {
			err = c.cf.deleteRecord(ctx, state.Zone, old.RecordID)
		}
		if err == nil && old.TunnelID != "" {
			err = c.deleteTunnel(ctx, old.TunnelID)
		}
		if err != nil {
			c.e.say("「%s」的后台 Tunnel 或网址没有删掉（%v），下次运行 on 或 off 会再试", old.Label, err)
			kept = append(kept, old)
			continue
		}
		c.e.say("→ 已清掉换下的「%s」", old.Label)
	}
	state.Nodes = kept
}

// rollback takes back this run's changes, newest first, and records what is left.
func (c *change) rollback(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Minute)
	defer cancel()
	c.e.say("正在撤销……")
	var failed []error
	for i := len(c.undo) - 1; i >= 0; i-- {
		if err := c.undo[i](ctx); err != nil {
			failed = append(failed, err)
		}
	}
	state := c.state
	if c.before != nil {
		restored := c.before.clone()
		// Keep note of anything this run made that is still there.
		for _, now := range state.Nodes {
			if restored.node(now.ID) == nil && (now.TunnelID != "" || now.RecordID != "") {
				restored.Nodes = append(restored.Nodes, now)
			}
		}
		restored.PanelRecordID = firstNonEmpty(restored.PanelRecordID, state.PanelRecordID)
		restored.RouteID = firstNonEmpty(restored.RouteID, state.RouteID)
		restored.WorkerName = firstNonEmpty(restored.WorkerName, state.WorkerName)
		restored.RuleAdded = restored.RuleAdded || state.RuleAdded
		*state = *restored
	} else {
		var left []Node
		for _, n := range state.Nodes {
			if n.TunnelID != "" || n.RecordID != "" {
				left = append(left, n)
			}
		}
		if len(left) > 0 {
			left = state.Nodes
		}
		state.Nodes = left
	}
	if c.before == nil && !state.made() {
		if err := c.record.remove(ctx); err != nil {
			failed = append(failed, err)
		}
		c.e.cacheState(nil)
	} else {
		if err := c.save(ctx); err != nil {
			failed = append(failed, err)
		}
		c.e.cacheState(state)
	}
	if c.before != nil {
		// This machine goes back now; the other on its next minute.
		if err := c.e.syncNow(ctx, c.p); err != nil {
			c.e.say("提示：%v", err)
		}
	}
	return errors.Join(failed...)
}
