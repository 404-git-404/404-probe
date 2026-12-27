package nearby

import (
	"context"
	"strings"
)

// nodeStatus is one machine as its own reports tell it.
type nodeStatus struct {
	node    Node
	role    string
	ok      bool
	problem string
	okAt    string
}

func (e *Env) look(ctx context.Context, p *pair) (*State, []nodeStatus, string, error) {
	state, _, err := p.state(ctx)
	if err != nil || state == nil || !state.Active {
		return state, nil, "", err
	}
	lease, _, err := p.store.Read(ctx)
	if err != nil {
		return state, nil, "", err
	}
	missing := ""
	var nodes []nodeStatus
	for i, id := range []string{lease.Holder, lease.Standby} {
		if id == "" {
			continue
		}
		node := state.node(id)
		if node == nil {
			missing = id
			continue
		}
		status := nodeStatus{node: *node, role: []string{"当班机", "备机"}[i], okAt: "从来没有"}
		report, found := p.report(ctx, id)
		switch {
		case !found:
			status.problem = "还没有回报（一分钟后再看）"
		case e.Now().Sub(report.At) > reportFresh:
			status.problem = "超过 3 分钟没有回报"
		case !report.OK:
			status.problem = firstNonEmpty(report.Problem, "还没有装好")
		default:
			status.ok = true
		}
		if found && !report.OKAt.IsZero() {
			status.okAt = report.OKAt.Local().Format("01-02 15:04:05")
		}
		nodes = append(nodes, status)
	}
	return state, nodes, missing, nil
}

// Status prints how the nearby panel is doing. It runs on either machine and
// needs no token.
func (e *Env) Status(ctx context.Context) error {
	e.defaults()
	p, err := e.pair()
	if err != nil {
		return err
	}
	state, nodes, missing, err := e.look(ctx, p)
	if err != nil {
		return err
	}
	if state == nil || !state.Active {
		e.say("就近访问：没有开启")
		if state != nil && state.made() {
			e.say("Cloudflare 上还有东西没删掉，在当班机运行 404-probe-install ha nearby off 可以删掉。")
		}
		return nil
	}
	e.say("就近访问：已开启")
	e.say("面板网址：%s", state.PanelOrigin)
	for _, n := range nodes {
		health := "正常"
		if !n.ok {
			health = "不正常（" + n.problem + "）"
		}
		e.say("  「%s」（%s）：%s　最近一次正常：%s", n.node.Label, n.role, health, n.okAt)
	}
	if missing != "" {
		e.say("  现在的备机还没加进来：在当班机运行 sudo 404-probe-install ha nearby on")
	}
	lease, _, err := p.store.Read(ctx)
	if err == nil && lease.Standby != "" {
		a, errA := p.store.Member(ctx, lease.Holder)
		b, errB := p.store.Member(ctx, lease.Standby)
		if skew, known := clockSkew(a, b); errA == nil && errB == nil && known {
			e.say("两台时钟差：%d 秒", int(skew.Round(1e9).Seconds()))
		}
	}
	if state.WorkerVersion != workerVersion {
		e.say("Worker：需要更新，在当班机运行一次 sudo 404-probe-install ha nearby on")
	} else {
		e.say("Worker：不需要更新")
	}
	return nil
}

// Summary is the line "ha status" adds.
func (e *Env) Summary(ctx context.Context) (string, error) {
	e.defaults()
	p, err := e.pair()
	if err != nil {
		return "", err
	}
	state, nodes, missing, err := e.look(ctx, p)
	if err != nil {
		return "", err
	}
	if state == nil || !state.Active {
		return "就近访问：没有开启", nil
	}
	var parts []string
	for _, n := range nodes {
		health := "正常"
		if !n.ok {
			health = "不正常"
		}
		parts = append(parts, n.node.Label+" "+health)
	}
	if missing != "" {
		parts = append(parts, "新备机还没加进来")
	}
	return "就近访问：已开启 " + state.PanelOrigin + "（" + strings.Join(parts, "，") + "）", nil
}
