// Package nearby sets up and keeps the nearby panel of a HA pair: the
// Cloudflare resources, the settings both machines follow, and the panel
// program and backend connector on each of them.
package nearby

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const defaultAPI = "https://api.cloudflare.com/client/v4"

// The permissions the token needs, as the Cloudflare page names them.
const (
	permTunnel  = "账户 → Cloudflare Tunnel → 编辑"
	permWorkers = "账户 → Workers 脚本 → 编辑"
	permDNS     = "区域 → DNS → 编辑"
	permRoutes  = "区域 → Workers 路由 → 编辑"
	permZone    = "区域 → 区域 → 读取"
)

// errUncertain marks a change that may or may not have been applied: the
// caller reads back before doing anything again.
var errUncertain = errors.New("结果不明")

// apiError is an answer of Cloudflare that refused a request.
type apiError struct {
	status     int
	code       int
	message    string
	permission string
}

func (e *apiError) Error() string {
	lower := strings.ToLower(e.message)
	switch {
	case e.status == http.StatusUnauthorized || e.code == 1000 || e.code == 6003 || e.code == 6111 ||
		strings.Contains(lower, "invalid api token") || strings.Contains(lower, "invalid access token"):
		return "Cloudflare 令牌不对（没有复制完整、已经删除或过期），请重新创建一个"
	case e.status == http.StatusForbidden || e.code == 10000 || e.code == 9109:
		return "Cloudflare 令牌缺少权限「" + e.permission + "」（或创建时没有选中这个账户、这个域名）"
	case e.status == http.StatusTooManyRequests:
		return "Cloudflare 接口请求太频繁，请过几分钟再运行"
	case strings.Contains(lower, "limit") || strings.Contains(lower, "maximum") || strings.Contains(lower, "quota") || strings.Contains(lower, "exceed"):
		return "达到了 Cloudflare 的数量上限：" + e.message
	}
	return fmt.Sprintf("Cloudflare 拒绝了请求（%d %d）：%s", e.status, e.code, e.message)
}

func notFound(err error) bool {
	var api *apiError
	return errors.As(err, &api) && api.status == http.StatusNotFound
}

type cloudflare struct {
	base  string
	token string
	http  *http.Client
	pause func(context.Context, time.Duration) bool
}

type envelope struct {
	Success bool            `json:"success"`
	Result  json.RawMessage `json:"result"`
	Errors  []struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"errors"`
	Info struct {
		Page       int `json:"page"`
		TotalPages int `json:"total_pages"`
	} `json:"result_info"`
}

// send makes one request. Reads and deletions (a second one answers "not
// found") are repeated; another change is sent once, except when Cloudflare
// says it did not take it (429).
func (c *cloudflare) send(ctx context.Context, method, path string, contentType string, body []byte, permission string) (envelope, error) {
	read := method == http.MethodGet
	repeatable := read || method == http.MethodDelete
	for attempt := 0; ; attempt++ {
		parsed, status, retryAfter, err := c.once(ctx, method, path, contentType, body)
		if err == nil && parsed.Success && status < 300 {
			return parsed, nil
		}
		if ctx.Err() != nil {
			if !read {
				return envelope{}, fmt.Errorf("%w（已中断）", errUncertain)
			}
			return envelope{}, ctx.Err()
		}
		lost := err != nil || status >= 500
		limited := status == http.StatusTooManyRequests
		if attempt < 3 && (limited || lost && repeatable) {
			wait := time.Duration(attempt+1) * 2 * time.Second
			if retryAfter > wait {
				wait = min(retryAfter, time.Minute)
			}
			if c.pause(ctx, wait) {
				continue
			}
		}
		switch {
		case lost && !read:
			return envelope{}, fmt.Errorf("Cloudflare 没有给出答复（%w）", errUncertain)
		case err != nil:
			return envelope{}, errors.New("连不上 Cloudflare 接口，检查这台机器的网络")
		case status >= 500:
			return envelope{}, fmt.Errorf("Cloudflare 接口暂时出错（%d），请稍后再运行", status)
		}
		failure := &apiError{status: status, permission: permission, message: http.StatusText(status)}
		if len(parsed.Errors) > 0 {
			failure.code, failure.message = parsed.Errors[0].Code, parsed.Errors[0].Message
		}
		return envelope{}, failure
	}
}

func (c *cloudflare) once(ctx context.Context, method, path, contentType string, body []byte) (envelope, int, time.Duration, error) {
	var parsed envelope
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return parsed, 0, 0, err
	}
	request.Header.Set("Authorization", "Bearer "+c.token)
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	response, err := c.http.Do(request)
	if err != nil {
		return parsed, 0, 0, err
	}
	defer response.Body.Close()
	seconds, _ := strconv.Atoi(response.Header.Get("Retry-After"))
	data, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return parsed, 0, 0, err
	}
	if json.Unmarshal(data, &parsed) != nil && response.StatusCode < 300 {
		return parsed, 0, 0, errors.New("unreadable answer")
	}
	return parsed, response.StatusCode, time.Duration(seconds) * time.Second, nil
}

func (c *cloudflare) call(ctx context.Context, method, path string, body any, permission string, out any) error {
	var data []byte
	contentType := ""
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return err
		}
		contentType = "application/json"
	}
	answer, err := c.send(ctx, method, path, contentType, data, permission)
	if err != nil || out == nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(answer.Result))
	decoder.UseNumber()
	if err := decoder.Decode(out); err != nil {
		if method == http.MethodGet {
			return errors.New("Cloudflare 的答复看不懂")
		}
		return fmt.Errorf("Cloudflare 的答复看不懂（%w）", errUncertain)
	}
	return nil
}

// list reads every page.
func list[T any](ctx context.Context, c *cloudflare, path string, query url.Values, permission string) ([]T, error) {
	var all []T
	if query == nil {
		query = url.Values{}
	}
	for page := 1; page <= 50; page++ {
		query.Set("page", strconv.Itoa(page))
		query.Set("per_page", "50")
		answer, err := c.send(ctx, http.MethodGet, path+"?"+query.Encode(), "", nil, permission)
		if err != nil {
			return nil, err
		}
		var items []T
		if err := json.Unmarshal(answer.Result, &items); err != nil {
			return nil, errors.New("Cloudflare 的答复看不懂")
		}
		all = append(all, items...)
		if len(items) == 0 || page >= answer.Info.TotalPages {
			return all, nil
		}
	}
	return nil, errors.New("Cloudflare 返回的列表太长")
}

type zone struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Account struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"account"`
}

func (c *cloudflare) zone(ctx context.Context, name string) (zone, bool, error) {
	zones, err := list[zone](ctx, c, "/zones", url.Values{"name": {name}}, permZone)
	if err != nil {
		return zone{}, false, err
	}
	for _, found := range zones {
		if strings.EqualFold(found.Name, name) {
			return found, true, nil
		}
	}
	return zone{}, false, nil
}

type tunnel struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (c *cloudflare) tunnels(ctx context.Context, account, name string) ([]tunnel, error) {
	found, err := list[tunnel](ctx, c, "/accounts/"+account+"/cfd_tunnel", url.Values{"name": {name}, "is_deleted": {"false"}}, permTunnel)
	if err != nil {
		return nil, err
	}
	named := found[:0]
	for _, t := range found {
		if t.Name == name {
			named = append(named, t)
		}
	}
	return named, nil
}

func (c *cloudflare) createTunnel(ctx context.Context, account, name string) (tunnel, error) {
	var created tunnel
	err := c.call(ctx, http.MethodPost, "/accounts/"+account+"/cfd_tunnel", map[string]string{"name": name, "config_src": "cloudflare"}, permTunnel, &created)
	return created, err
}

func (c *cloudflare) tunnelToken(ctx context.Context, account, id string) (string, error) {
	var token string
	err := c.call(ctx, http.MethodGet, "/accounts/"+account+"/cfd_tunnel/"+id+"/token", nil, permTunnel, &token)
	if err == nil && (len(token) < 16 || strings.ContainsAny(token, " \r\n")) {
		err = errors.New("Cloudflare 返回的连接器令牌无法识别")
	}
	return token, err
}

func (c *cloudflare) deleteTunnel(ctx context.Context, account, id string) error {
	// A connector that was just stopped may still be listed.
	if err := c.call(ctx, http.MethodDelete, "/accounts/"+account+"/cfd_tunnel/"+id+"/connections", nil, permTunnel, nil); err != nil && !notFound(err) {
		return err
	}
	err := c.call(ctx, http.MethodDelete, "/accounts/"+account+"/cfd_tunnel/"+id, nil, permTunnel, nil)
	if notFound(err) {
		return nil
	}
	return err
}

// tunnelConfig is a tunnel's configuration as Cloudflare holds it. Config is
// kept as generic JSON so that nothing unknown is lost on writing it back.
type tunnelConfig struct {
	Source string         `json:"source"`
	Config map[string]any `json:"config"`
}

func (c *cloudflare) tunnelConfig(ctx context.Context, account, id string) (tunnelConfig, error) {
	var config tunnelConfig
	err := c.call(ctx, http.MethodGet, "/accounts/"+account+"/cfd_tunnel/"+id+"/configurations", nil, permTunnel, &config)
	return config, err
}

func (c *cloudflare) putTunnelConfig(ctx context.Context, account, id string, config map[string]any) error {
	return c.call(ctx, http.MethodPut, "/accounts/"+account+"/cfd_tunnel/"+id+"/configurations", map[string]any{"config": config}, permTunnel, nil)
}

type record struct {
	ID      string `json:"id,omitempty"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	Proxied bool   `json:"proxied"`
	Comment string `json:"comment"`
	TTL     int    `json:"ttl"`
}

func (c *cloudflare) records(ctx context.Context, zoneID, name string) ([]record, error) {
	found, err := list[record](ctx, c, "/zones/"+zoneID+"/dns_records", url.Values{"name.exact": {name}}, permDNS)
	if err != nil {
		return nil, err
	}
	named := found[:0]
	for _, r := range found {
		if strings.EqualFold(r.Name, name) {
			named = append(named, r)
		}
	}
	return named, nil
}

func (c *cloudflare) createRecord(ctx context.Context, zoneID string, r record) (record, error) {
	var created record
	err := c.call(ctx, http.MethodPost, "/zones/"+zoneID+"/dns_records", r, permDNS, &created)
	return created, err
}

func (c *cloudflare) updateRecord(ctx context.Context, zoneID, id string, r record) error {
	r.ID = ""
	return c.call(ctx, http.MethodPut, "/zones/"+zoneID+"/dns_records/"+id, r, permDNS, nil)
}

func (c *cloudflare) deleteRecord(ctx context.Context, zoneID, id string) error {
	err := c.call(ctx, http.MethodDelete, "/zones/"+zoneID+"/dns_records/"+id, nil, permDNS, nil)
	if notFound(err) {
		return nil
	}
	return err
}

type binding struct {
	Type string `json:"type"`
	Name string `json:"name"`
	Text string `json:"text,omitempty"`
}

// worker returns the plain variables of a Worker; found is false when there is
// no Worker of that name.
func (c *cloudflare) worker(ctx context.Context, account, name string) (vars map[string]string, found bool, err error) {
	var settings struct {
		Bindings []binding `json:"bindings"`
	}
	err = c.call(ctx, http.MethodGet, "/accounts/"+account+"/workers/scripts/"+name+"/settings", nil, permWorkers, &settings)
	if notFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	vars = map[string]string{}
	for _, b := range settings.Bindings {
		if b.Type == "plain_text" {
			vars[b.Name] = b.Text
		}
	}
	return vars, true, nil
}

func (c *cloudflare) uploadWorker(ctx context.Context, account, name string, script []byte, bindings []binding) error {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	metadata, err := json.Marshal(map[string]any{"main_module": "worker.mjs", "compatibility_date": "2026-01-01", "bindings": bindings})
	if err != nil {
		return err
	}
	for _, part := range []struct {
		name, file, kind string
		data             []byte
	}{{"metadata", "metadata.json", "application/json", metadata}, {"worker.mjs", "worker.mjs", "application/javascript+module", script}} {
		header := textproto.MIMEHeader{}
		header.Set("Content-Disposition", fmt.Sprintf(`form-data; name=%q; filename=%q`, part.name, part.file))
		header.Set("Content-Type", part.kind)
		writer, err := form.CreatePart(header)
		if err != nil {
			return err
		}
		if _, err := writer.Write(part.data); err != nil {
			return err
		}
	}
	if err := form.Close(); err != nil {
		return err
	}
	_, err = c.send(ctx, http.MethodPut, "/accounts/"+account+"/workers/scripts/"+name, form.FormDataContentType(), body.Bytes(), permWorkers)
	return err
}

// hideWorker turns off the workers.dev and preview addresses.
func (c *cloudflare) hideWorker(ctx context.Context, account, name string) error {
	return c.call(ctx, http.MethodPost, "/accounts/"+account+"/workers/scripts/"+name+"/subdomain",
		map[string]bool{"enabled": false, "previews_enabled": false}, permWorkers, nil)
}

func (c *cloudflare) deleteWorker(ctx context.Context, account, name string) error {
	err := c.call(ctx, http.MethodDelete, "/accounts/"+account+"/workers/scripts/"+name, nil, permWorkers, nil)
	if notFound(err) {
		return nil
	}
	return err
}

type route struct {
	ID       string `json:"id,omitempty"`
	Pattern  string `json:"pattern"`
	Script   string `json:"script,omitempty"`
	FailOpen *bool  `json:"request_limit_fail_open,omitempty"`
}

func (c *cloudflare) routes(ctx context.Context, zoneID string) ([]route, error) {
	var routes []route
	err := c.call(ctx, http.MethodGet, "/zones/"+zoneID+"/workers/routes", nil, permRoutes, &routes)
	return routes, err
}

func (c *cloudflare) createRoute(ctx context.Context, zoneID string, r route) (route, error) {
	var created route
	err := c.call(ctx, http.MethodPost, "/zones/"+zoneID+"/workers/routes", r, permRoutes, &created)
	return created, err
}

func (c *cloudflare) updateRoute(ctx context.Context, zoneID, id string, r route) error {
	r.ID = ""
	return c.call(ctx, http.MethodPut, "/zones/"+zoneID+"/workers/routes/"+id, r, permRoutes, nil)
}

func (c *cloudflare) deleteRoute(ctx context.Context, zoneID, id string) error {
	err := c.call(ctx, http.MethodDelete, "/zones/"+zoneID+"/workers/routes/"+id, nil, permRoutes, nil)
	if notFound(err) {
		return nil
	}
	return err
}
