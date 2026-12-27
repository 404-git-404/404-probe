// 404-probe 就近访问的 Worker。由 `404-probe-install ha nearby on` 上传和更新，不要手工改。
//
// 变量：WORKER_KEY（密钥）、REPLICAS（机器列表 JSON）、AGENT_ORIGIN（原网址）、VERSION。
// 不记日志；任何响应里都不带后台网址和密钥。

const KEY_HEADER = "X-404-Probe-Worker-Key";
const SENT_HEADER = "X-404-Sent-At";
const NODE_HEADER = "X-404-Probe-Node";
const HEADER_TIMEOUT_MS = 3000;
const PROBE_TIMEOUT_MS = 2000;
// 不超过这个大小的请求体先读进来，这样 530 时还能换一台重发。
const RESEND_LIMIT = 8 * 1024 * 1024;

function distanceKm(lat1, lon1, lat2, lon2) {
  const rad = Math.PI / 180;
  const a = Math.sin(((lat2 - lat1) * rad) / 2) ** 2 +
    Math.cos(lat1 * rad) * Math.cos(lat2 * rad) * Math.sin(((lon2 - lon1) * rad) / 2) ** 2;
  return 2 * 6371 * Math.asin(Math.sqrt(a));
}

// 从近到远排好的机器。访客或机器没有经纬度时按列表顺序。
function byDistance(replicas, cf) {
  const lat = parseFloat(cf.latitude);
  const lon = parseFloat(cf.longitude);
  if (!Number.isFinite(lat) || !Number.isFinite(lon)) return [...replicas];
  const far = (r) => (Number.isFinite(r.lat) && Number.isFinite(r.lon) ? distanceKm(lat, lon, r.lat, r.lon) : Infinity);
  return [...replicas].sort((a, b) => {
    const x = far(a);
    const y = far(b);
    return x === y ? 0 : x - y;
  });
}

function sameText(a, b) {
  if (typeof a !== "string" || typeof b !== "string" || a.length !== b.length || !b) return false;
  let diff = 0;
  for (let i = 0; i < a.length; i++) diff |= a.charCodeAt(i) ^ b.charCodeAt(i);
  return diff === 0;
}

// 只限制等响应头的时间；收到以后取消计时，长连接不受限。
async function timedFetch(url, init, timeoutMs) {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), timeoutMs);
  try {
    return await fetch(url, { ...init, signal: controller.signal });
  } finally {
    clearTimeout(timer);
  }
}

function discard(response) {
  response.body?.cancel?.().catch?.(() => {});
}

function target(replica, from) {
  const url = new URL(replica.url);
  url.pathname = from.pathname;
  url.search = from.search;
  return url.href;
}

function forwardHeaders(request, env, write) {
  const headers = new Headers(request.headers);
  headers.delete("Host");
  headers.delete(KEY_HEADER);
  headers.delete(SENT_HEADER);
  headers.set(KEY_HEADER, env.WORKER_KEY);
  if (write) headers.set(SENT_HEADER, String(Date.now()));
  return headers;
}

async function healthy(replica, env) {
  try {
    const response = await timedFetch(
      new URL("/healthz", replica.url).href,
      { method: "GET", headers: { [KEY_HEADER]: env.WORKER_KEY }, redirect: "manual" },
      PROBE_TIMEOUT_MS,
    );
    const ok = response.status === 204 && response.headers.has(NODE_HEADER);
    discard(response);
    return ok;
  } catch {
    return false;
  }
}

// 这个答复不是面板程序给的，是路上出的错。
function notFromPanel(response) {
  return response.status >= 500 && !response.headers.has(NODE_HEADER);
}

function errorJSON(status, code, message) {
  return new Response(JSON.stringify({ error: { code, message } }) + "\n", {
    status,
    headers: { "Content-Type": "application/json", "Cache-Control": "no-store" },
  });
}

function escapeHTML(text) {
  return String(text).replace(/[&<>"']/g, (c) => `&#${c.charCodeAt(0)};`);
}

function unavailable(env, path) {
  const origin = env.AGENT_ORIGIN || "";
  if (path.startsWith("/api/")) {
    return errorJSON(503, "panel_unavailable", `就近访问暂时连不上任何一台机器，可以先用原网址：${origin}`);
  }
  const link = escapeHTML(origin);
  const page = `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1"><title>面板暂时打不开</title></head>
<body style="font:16px/1.7 system-ui,sans-serif;max-width:32rem;margin:15vh auto;padding:0 1.5rem">
<h1 style="font-size:1.25rem">面板暂时打不开</h1>
<p>就近访问现在连不上任何一台机器。过一会儿再刷新，或者先用原网址打开：</p>
<p><a href="${link}">${link}</a></p>
</body></html>
`;
  return new Response(page, {
    status: 503,
    headers: { "Content-Type": "text/html; charset=utf-8", "Cache-Control": "no-store" },
  });
}

async function read(request, env, url, order) {
  const init = { method: request.method, headers: forwardHeaders(request, env, false), redirect: "manual" };
  for (const replica of order) {
    try {
      const response = await timedFetch(target(replica, url), init, HEADER_TIMEOUT_MS);
      if (!notFromPanel(response)) return response;
      discard(response);
    } catch {}
  }
  return unavailable(env, url.pathname);
}

async function write(request, env, url, order) {
  let body = request.body;
  let resendable = !body;
  const lengthHeader = request.headers.get("Content-Length");
  const length = lengthHeader !== null && /^\d+$/.test(lengthHeader) ? Number(lengthHeader) : NaN;
  if (body && Number.isFinite(length) && length <= RESEND_LIMIT) {
    body = await request.arrayBuffer();
    resendable = true;
  }

  let chosen = order.length - 1;
  for (let i = 0; i < order.length - 1; i++) {
    if (await healthy(order[i], env)) {
      chosen = i;
      break;
    }
  }
  const candidates = [order[chosen], ...order.filter((_, i) => i !== chosen)];

  for (const replica of candidates) {
    const init = { method: request.method, headers: forwardHeaders(request, env, true), redirect: "manual" };
    if (body) {
      init.body = body;
      if (!resendable) init.duplex = "half";
    }
    let response;
    try {
      // 写入可能要处理很久，不设时限：超时以后无从知道做没做。
      response = await fetch(target(replica, url), init);
    } catch {
      break;
    }
    if (!notFromPanel(response)) return response;
    const status = response.status;
    discard(response);
    // 530 是隧道没连上，请求肯定没送到，才换一台。
    if (status !== 530 || !resendable) break;
  }
  return errorJSON(504, "outcome_unknown", "没有确认成功，请刷新看一下");
}

function missing() {
  return new Response("404 page not found\n", { status: 404, headers: { "Cache-Control": "no-store" } });
}

// 解码并规整路径，挡住重复斜杠、转义字符、相对段和大小写绕过。
function isInternalPath(rawPath) {
  let decoded;
  try {
    decoded = decodeURIComponent(rawPath);
  } catch {
    return true;
  }
  const normalized = decoded.replace(/\\/g, "/");
  const trailingSlash = normalized.endsWith("/");
  const parts = [];
  for (const part of normalized.split("/")) {
    if (!part || part === ".") continue;
    if (part === "..") parts.pop();
    else parts.push(part);
  }
  const cleaned = "/" + parts.join("/") + (trailingSlash && parts.length > 0 ? "/" : "");
  const lower = cleaned.toLowerCase();
  if (lower.startsWith("/.404-probe") || lower.startsWith("/healthz/")) return true;
  // 只放行字面精确的 /healthz（供自检确认选中的机器），其他写法一律挡掉。
  if (lower === "/healthz" && rawPath !== "/healthz") return true;
  return false;
}

export default {
  async fetch(request, env) {
    const url = new URL(request.url);
    const cf = request.cf || {};
    if (url.pathname === "/.404-probe/where") {
      if (request.method !== "GET" || !sameText(request.headers.get(KEY_HEADER), env.WORKER_KEY)) return missing();
      return Response.json(
        {
          latitude: cf.latitude ?? "",
          longitude: cf.longitude ?? "",
          city: cf.city ?? "",
          country: cf.country ?? "",
          version: env.VERSION ?? "",
        },
        { headers: { "Cache-Control": "no-store" } },
      );
    }
    // 只给两台机器和本 Worker 用的地址，不对外。
    if (isInternalPath(url.pathname)) return missing();

    let replicas = [];
    try {
      replicas = JSON.parse(env.REPLICAS);
    } catch {}
    if (!Array.isArray(replicas) || replicas.length === 0) return unavailable(env, url.pathname);
    const order = byDistance(replicas, cf);
    if (request.method === "GET" || request.method === "HEAD") return read(request, env, url, order);
    return write(request, env, url, order);
  },
};
