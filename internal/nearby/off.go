package nearby

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

const stopLimit = 100 * time.Second // the other machine's timer runs every minute

// Off deletes what On made and puts back what it changed. With o.Local there is
// no token: only the two machines' programs stop, and what is left at
// Cloudflare is listed.
func (e *Env) Off(ctx context.Context, o Options) error {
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
	lease, _, err := p.store.Read(ctx)
	if err != nil {
		return errors.New("读不到 R2 租约，检查网络后再试")
	}
	if lease.Holder != p.config.Node {
		return errors.New("这台不是当班机。请到当班机上运行")
	}
	state, etag, err := p.state(ctx)
	if err != nil {
		return err
	}
	if state == nil {
		e.say("就近访问没有开启，没有要删的东西。")
		return nil
	}
	record := &stored{p, etag}
	warning := "将删掉开通时建的东西、恢复改过的，两台的面板程序和连接器会停掉。面板网址 " + state.PanelOrigin + " 之后打不开，原网址不受影响。"
	if o.Local {
		warning = "不用令牌：只停掉两台机器上的面板程序和连接器，Cloudflare 上的东西要你到网页上手动删。"
	}
	e.say("%s", warning)
	answer, err := e.Console.Ask("继续吗？[y/N] ")
	if err != nil {
		return err
	}
	if !strings.EqualFold(strings.TrimSpace(answer), "y") {
		return errors.New("已取消，没有改动")
	}
	c := &change{e: e, p: p, record: record, state: state, lease: lease, mark: "404-probe-nearby " + state.Owner}
	if !o.Local {
		token, err := e.token(o.TokenFile)
		if err != nil {
			return err
		}
		c.cf = &cloudflare{base: e.API, token: token, http: e.HTTP, pause: e.Pause}
		// A wrong token is found before anything is stopped.
		if found, ok, err := c.cf.zone(ctx, state.ZoneName); err != nil {
			return err
		} else if !ok || found.ID != state.Zone {
			return errors.New("这个令牌看不到域名 " + state.ZoneName + "，请用开通时那个账户和域名创建")
		}
	}

	state.Active = false
	if err := c.save(ctx); err != nil {
		return err
	}
	e.cacheState(state)
	var failed []string
	try := func(what string, run func() error) {
		e.say("→ %s", what)
		err := run()
		if err == nil {
			err = c.save(context.WithoutCancel(ctx))
		}
		if err != nil {
			failed = append(failed, what+"："+err.Error())
			e.say("  没有成功：%v", err)
		}
	}
	if !o.Local {
		// First the way in, so that the address leaves the panel programs
		// before they stop.
		try("删掉 Worker 路由", func() error { return c.dropRoute(ctx) })
		try("删掉面板网址的 DNS 记录", func() error {
			return c.dropRecord(ctx, hostOf(state.PanelOrigin), &state.PanelRecordID)
		})
		if state.RuleAdded {
			c.rule = ruleChange{account: state.Account, tunnel: state.ExistingTunnel, agentHost: hostOf(state.AgentOrigin),
				panelHost: hostOf(state.PanelOrigin), agentOrigin: state.AgentOrigin, ours: true}
			try("从现有 Tunnel 去掉面板网址的入口", func() error { return c.removeRule(ctx) })
		}
	}
	e.say("→ 停掉两台的面板程序和连接器")
	if err := e.syncNow(ctx, p); err != nil {
		failed = append(failed, "停掉本机程序："+err.Error())
		e.say("  没有成功：%v", err)
	}
	c.awaitStopped(ctx, lease.Standby)
	if o.Local {
		e.say("")
		e.say("两台的程序已经停掉。请到 Cloudflare 网页上手动删掉下面这些（原网址和原来的 Tunnel 别删）：")
		for _, item := range leftovers(state) {
			e.say("  - %s", item)
		}
		e.say("也可以以后建一个令牌，再运行 404-probe-install ha nearby off 让程序删。")
		return joined(failed)
	}
	for i := range state.Nodes {
		node := &state.Nodes[i]
		try("删掉后台网址 "+node.Host, func() error { return c.dropRecord(ctx, node.Host, &node.RecordID) })
	}
	if state.WorkerName != "" {
		try("删掉 Worker "+state.WorkerName, func() error { return c.dropWorker(ctx) })
	}
	for i := range state.Nodes {
		node := &state.Nodes[i]
		try("删掉「"+node.Label+"」的后台 Tunnel", func() error { return c.dropTunnel(ctx, node) })
	}
	if len(failed) > 0 || state.made() {
		e.cacheState(state)
		return fmt.Errorf("有些东西没有删掉，处理后再运行一次 ha nearby off：\n  %s", strings.Join(failed, "\n  "))
	}
	if err := record.remove(context.WithoutCancel(ctx)); err != nil {
		return err
	}
	e.cacheState(nil)
	e.say("就近访问已经关闭。现在可以删掉这个 Cloudflare 令牌。")
	return nil
}

func joined(failed []string) error {
	if len(failed) == 0 {
		return nil
	}
	return errors.New(strings.Join(failed, "；"))
}

// awaitStopped waits for the other machine to say it has stopped.
func (c *change) awaitStopped(ctx context.Context, standby string) {
	e := c.e
	running := func() bool {
		report, ok := c.p.report(ctx, standby)
		return ok && report.Running && e.Now().Sub(report.At) < reportFresh
	}
	if standby == "" || !running() {
		return
	}
	e.say("  等备机停掉它的那一份（最多一两分钟）")
	if !e.wait(ctx, stopLimit, func() bool { return !running() }) {
		e.say("  备机还没有回报。它联网后会自己停掉。")
	}
}

func (c *change) dropRoute(ctx context.Context) error {
	state := c.state
	routes, err := c.cf.routes(ctx, state.Zone)
	if err != nil {
		return err
	}
	workerName := firstNonEmpty(state.WorkerName, "404-probe-nearby-"+state.Owner)
	for _, r := range routes {
		byID := state.RouteID != "" && r.ID == state.RouteID
		byName := strings.EqualFold(r.Pattern, hostOf(state.PanelOrigin)+"/*") && workerName != "" && r.Script == workerName
		if byID || byName {
			if err := c.cf.deleteRoute(ctx, state.Zone, r.ID); err != nil {
				return err
			}
		}
	}
	state.RouteID, state.RouteFailOpen = "", false
	return nil
}

// dropRecord deletes only what carries our id or mark.
func (c *change) dropRecord(ctx context.Context, host string, id *string) error {
	records, err := c.cf.records(ctx, c.state.Zone, host)
	if err != nil {
		return err
	}
	for _, r := range records {
		if c.ours(r, *id) {
			if err := c.cf.deleteRecord(ctx, c.state.Zone, r.ID); err != nil {
				return err
			}
		}
	}
	*id = ""
	return nil
}

func (c *change) dropWorker(ctx context.Context) error {
	state := c.state
	vars, found, err := c.cf.worker(ctx, state.Account, state.WorkerName)
	if err != nil {
		return err
	}
	if found && vars["OWNER"] == state.Owner {
		if err := c.cf.deleteWorker(ctx, state.Account, state.WorkerName); err != nil {
			return err
		}
	}
	state.WorkerName, state.WorkerVersion = "", ""
	return nil
}

func (c *change) dropTunnel(ctx context.Context, node *Node) error {
	found, err := c.cf.tunnels(ctx, c.state.Account, node.TunnelName)
	if err != nil {
		return err
	}
	ids := map[string]bool{}
	for _, t := range found {
		ids[t.ID] = true
	}
	// One renamed by hand is still ours by id.
	if node.TunnelID != "" {
		ids[node.TunnelID] = true
	}
	for id := range ids {
		if err := c.deleteTunnel(ctx, id); err != nil {
			return err
		}
	}
	node.TunnelID, node.TunnelToken = "", ""
	return nil
}
