package nearby

// The tunnel that already carries the panel and the Agents gets one more
// ingress rule, so that the panel address still leads to the machine on duty
// when the Worker's free quota is used up. Its configuration is replaced as a
// whole by the API, so this is done with care: keep a copy, change one entry,
// look again before writing, compare after writing, and write the copy back if
// anything is off.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"strings"
	"time"
)

// errSkipRule means the rule is left out; the setup goes on without it.
var errSkipRule = errors.New("跳过现有 Tunnel")

func skipRule(why string) error { return fmt.Errorf("%w：%s", errSkipRule, why) }

type ruleChange struct {
	account, tunnel       string
	agentHost, panelHost  string
	agentOrigin           string
	ours                  bool // a rule for the panel address is one we added
}

func ruleHost(rule any) (string, string) {
	entry, _ := rule.(map[string]any)
	host, _ := entry["hostname"].(string)
	path, _ := entry["path"].(string)
	return strings.ToLower(host), path
}

// covers reports whether a rule would take requests for host (including
// wildcard or hostname-less rules with a path, which would intercept matching
// paths of host if left ahead of our rule).
func covers(rule any, host string) bool {
	name, _ := ruleHost(rule)
	if name == "" || name == "*" || name == host {
		return true
	}
	suffix, wild := strings.CutPrefix(name, "*")
	return wild && strings.HasSuffix(host, suffix)
}

func ingressOf(config map[string]any) []any {
	ingress, _ := config["ingress"].([]any)
	return ingress
}

// withRule returns the configuration with our rule for the panel address: a copy
// of the Agent rule under the panel host. changed is false when it is there.
func (c ruleChange) withRule(current tunnelConfig) (next map[string]any, changed bool, err error) {
	if current.Source == "local" || current.Config == nil {
		return nil, false, skipRule("现有的 Tunnel 是用本机配置文件管理的")
	}
	config := deepCopy(current.Config)
	ingress := ingressOf(config)
	var agent map[string]any
	for _, rule := range ingress {
		if host, path := ruleHost(rule); host == c.agentHost && path == "" {
			agent, _ = rule.(map[string]any)
			break
		}
	}
	if agent == nil {
		return nil, false, skipRule("在现有 Tunnel 里找不到原网址 " + c.agentHost + " 的入口")
	}
	want := deepCopy(agent)
	want["hostname"] = c.panelHost
	for i, rule := range ingress {
		host, path := ruleHost(rule)
		if host != c.panelHost {
			continue
		}
		if !c.ours {
			return nil, false, errors.New("现有 Tunnel 里已经有 " + c.panelHost + " 的入口，不是本程序加的。换一个面板网址，或先删掉那一条")
		}
		if path != "" {
			continue
		}
		if reflect.DeepEqual(rule, any(want)) {
			return nil, false, nil
		}
		ingress[i] = want
		config["ingress"] = ingress
		return config, true, nil
	}
	at := len(ingress)
	for i, rule := range ingress {
		if covers(rule, c.panelHost) {
			at = i
			break
		}
	}
	next2 := append(append(append([]any{}, ingress[:at]...), want), ingress[at:]...)
	config["ingress"] = next2
	return config, true, nil
}

// withoutRule removes only our rule.
func (c ruleChange) withoutRule(current tunnelConfig) (map[string]any, bool) {
	if current.Config == nil {
		return nil, false
	}
	config := deepCopy(current.Config)
	kept := []any{}
	changed := false
	for _, rule := range ingressOf(config) {
		if host, path := ruleHost(rule); host == c.panelHost && path == "" {
			changed = true
			continue
		}
		kept = append(kept, rule)
	}
	config["ingress"] = kept
	return config, changed
}

func deepCopy(value map[string]any) map[string]any {
	data, _ := json.Marshal(value)
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.UseNumber()
	var copied map[string]any
	_ = decoder.Decode(&copied)
	return copied
}

// holds reports whether got has everything that was sent. Cloudflare may add
// defaults of its own; it must not lose or change anything.
func holds(got, sent any) bool {
	switch want := sent.(type) {
	case map[string]any:
		have, ok := got.(map[string]any)
		if !ok {
			return false
		}
		for key, value := range want {
			if found, present := have[key]; !present && value != nil || present && !holds(found, value) {
				return false
			}
		}
		return true
	case []any:
		have, ok := got.([]any)
		if !ok || len(have) != len(want) {
			return false
		}
		for i := range want {
			if !holds(have[i], want[i]) {
				return false
			}
		}
		return true
	default:
		return reflect.DeepEqual(got, sent)
	}
}

// agentServing asks the Agent address as the pair's own checks do.
func (e *Env) agentServing(ctx context.Context, origin string, limit time.Duration) bool {
	return e.wait(ctx, limit, func() bool {
		status, _, _, err := e.get(ctx, origin+"/api/v1/ha/ping", "")
		return err == nil && status == http.StatusOK
	})
}

// hasForeignIngress reports whether after contains an ingress rule that could
// not have come from before (or our panelHost rule), indicating another writer
// changed the tunnel concurrently.
func hasForeignIngress(after, before map[string]any, panelHost string) bool {
	beforeRules := ingressOf(before)
	for _, rule := range ingressOf(after) {
		if host, path := ruleHost(rule); host == panelHost && path == "" {
			continue
		}
		matched := false
		for _, old := range beforeRules {
			if holds(old, rule) {
				matched = true
				break
			}
		}
		if !matched {
			return true
		}
	}
	return false
}

// editTunnel applies change to the existing tunnel. beforeWrite, when non-nil,
// runs after all pre-write checks succeed and immediately before PUT.
func (e *Env) editTunnel(ctx context.Context, cf *cloudflare, c ruleChange,
	change func(tunnelConfig) (map[string]any, bool, error),
	beforeWrite func(context.Context) error) error {
	before, err := cf.tunnelConfig(ctx, c.account, c.tunnel)
	if notFound(err) {
		return skipRule("现有的 Tunnel 不在这个账户里，或者没有网页上管理的配置")
	}
	if err != nil {
		return err
	}
	next, changed, err := change(before)
	if err != nil || !changed {
		return err
	}
	if !e.agentServing(ctx, c.agentOrigin, 10*time.Second) {
		return errors.New("原网址现在访问不正常，没有改现有的 Tunnel")
	}
	backup, err := json.MarshalIndent(before.Config, "", "  ")
	if err != nil {
		return err
	}
	name := fmt.Sprintf("%s/tunnel-config-%d.json", cacheDir, e.Now().UnixNano())
	if err := os.MkdirAll(e.at(cacheDir), 0700); err != nil {
		return err
	}
	if _, err := e.writeFile(name, backup, 0600, ""); err != nil {
		return err
	}
	again, err := cf.tunnelConfig(ctx, c.account, c.tunnel)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(again.Config, before.Config) {
		return errors.New("现有 Tunnel 的配置刚被别处改了，没有写入。请过一会儿重新运行")
	}
	if beforeWrite != nil {
		if err := beforeWrite(ctx); err != nil {
			return err
		}
	}

	// From here on an interruption must not leave it half checked.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	restore := func(why string) error {
		for range 3 {
			err := cf.putTunnelConfig(ctx, c.account, c.tunnel, before.Config)
			if got, readErr := cf.tunnelConfig(ctx, c.account, c.tunnel); readErr == nil && holds(any(got.Config), any(before.Config)) {
				return errors.New(why + "，已经写回原来的配置")
			} else if err == nil && readErr == nil {
				break
			}
			e.Pause(ctx, 2*time.Second)
		}
		return fmt.Errorf("%s，写回原配置也没有成功。原配置存在这台机器的 %s，请到 Cloudflare 网页上核对原网址 %s 的入口", why, name, c.agentHost)
	}
	putErr := cf.putTunnelConfig(ctx, c.account, c.tunnel, next)
	// A definite refusal from Cloudflare means our PUT did not apply; do not
	// risk restoring stale config over a concurrent change.
	if putErr != nil && !errors.Is(putErr, errUncertain) {
		return putErr
	}
	after, err := cf.tunnelConfig(ctx, c.account, c.tunnel)
	for attempt := 0; err != nil && attempt < 3; attempt++ {
		e.Pause(ctx, 2*time.Second)
		after, err = cf.tunnelConfig(ctx, c.account, c.tunnel)
	}
	switch {
	case err != nil:
		return restore("写入后读不回现有 Tunnel 的配置")
	case holds(any(after.Config), any(next)):
	case reflect.DeepEqual(after.Config, before.Config):
		if putErr == nil {
			putErr = errors.New("写入现有 Tunnel 没有生效")
		}
		return putErr
	default:
		if hasForeignIngress(after.Config, before.Config, c.panelHost) {
			return fmt.Errorf("现有 Tunnel 的配置刚被别处改过，没有写回原配置以免覆盖。原配置存在这台机器的 %s，请到 Cloudflare 网页上核对原网址 %s 的入口", name, c.agentHost)
		}
		return restore("读回的现有 Tunnel 配置和写入的不一样")
	}
	if !e.agentServing(ctx, c.agentOrigin, 30*time.Second) {
		if latest, readErr := cf.tunnelConfig(ctx, c.account, c.tunnel); readErr == nil && !reflect.DeepEqual(latest.Config, after.Config) {
			return fmt.Errorf("写入后原网址访问不正常，但现有 Tunnel 的配置刚被别处改过，没有写回原配置以免覆盖。原配置存在这台机器的 %s，请到 Cloudflare 网页上核对原网址 %s 的入口", name, c.agentHost)
		}
		return restore("写入后原网址访问不正常")
	}
	return nil
}
