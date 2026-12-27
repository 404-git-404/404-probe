package nearby

import (
	"context"
	"errors"
)

// Hooks is the nearby panel's part in the pair's own commands.
type Hooks struct{ Env *Env }

// Guard stops the machine on duty from ending a pair whose nearby panel is on.
// A broken or unreadable nearby state must not trap the pair in HA mode.
func (h Hooks) Guard(ctx context.Context) error {
	e := h.Env
	e.defaults()
	p, err := e.pair()
	if err != nil {
		return nil
	}
	state, _, err := p.state(ctx)
	if err != nil {
		e.say("读不到或看不懂 R2 上的就近访问设置（%v），不阻止退出主备；如果 Cloudflare 上还留着相关配置，请稍后手动删掉。", err)
		return nil
	}
	if state != nil && state.Active {
		return errors.New("就近访问还开着。先运行 sudo 404-probe-install ha nearby off，再运行 ha leave")
	}
	return nil
}

// Install adds the timer. It does not turn anything on.
func (h Hooks) Install(ctx context.Context) error {
	h.Env.defaults()
	return h.Env.installTimer(ctx)
}

// Remove deletes this machine's part and lists what stays at Cloudflare.
func (h Hooks) Remove(ctx context.Context, over bool) error {
	e := h.Env
	e.defaults()
	state := e.cachedState()
	me := ""
	if p, err := e.pair(); err == nil {
		me = p.config.Node
		if current, _, err := p.state(ctx); err == nil && current != nil {
			state = current
		}
	}
	if err := e.remove(ctx, true); err != nil {
		return err
	}
	if state == nil || !state.made() {
		return nil
	}
	if !over {
		if node := state.node(me); node != nil {
			e.say("就近访问由当班机管理。这台的后台网址 %s 和 Tunnel %s 还在 Cloudflare 上：", node.Host, node.TunnelName)
			e.say("换上新备机后在当班机运行一次 sudo 404-probe-install ha nearby on 会自动清掉；不再用就在当班机运行 ha nearby off。")
		}
		return nil
	}
	e.say("Cloudflare 上还留着就近访问的这些东西，请到网页上手动删掉（原网址和原来的 Tunnel 不受影响）：")
	for _, item := range leftovers(state) {
		e.say("  - %s", item)
	}
	return nil
}

// Joined tells a new standby how to become part of the nearby panel.
func (h Hooks) Joined(ctx context.Context) {
	e := h.Env
	e.defaults()
	p, err := e.pair()
	if err != nil {
		return
	}
	if state, _, err := p.state(ctx); err == nil && state != nil && state.Active {
		e.say("就近访问开着：请回到当班机运行一次 sudo 404-probe-install ha nearby on，把这台新备机加进去。")
	}
}

// Forgot says what becomes of a removed standby's part.
func (h Hooks) Forgot(ctx context.Context, node string) {
	e := h.Env
	e.defaults()
	p, err := e.pair()
	if err != nil {
		return
	}
	state, _, err := p.state(ctx)
	if err != nil || state == nil {
		return
	}
	if old := state.node(node); old != nil && old.TunnelID != "" {
		e.say("它在就近访问里的后台网址 %s 和 Tunnel %s 还在 Cloudflare 上。加好新备机后在当班机运行一次 sudo 404-probe-install ha nearby on 会自动清掉。", old.Host, old.TunnelName)
	}
}
