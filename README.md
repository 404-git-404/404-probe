# 404-probe

> v1.6.0 Stable：详见 [发布说明](RELEASE_NOTES_v1.6.0.md)。
> v1.5.1 Stable：详见 [发布说明](RELEASE_NOTES_v1.5.1.md)。
> v1.5.0 Stable：详见 [发布说明](RELEASE_NOTES_v1.5.0.md)。
> v1.4.1 Stable：详见 [发布说明](RELEASE_NOTES_v1.4.1.md)。
> v1.4.0 Stable：详见 [发布说明](RELEASE_NOTES_v1.4.0.md)。
> v1.3.1 Stable（**未新增数据库迁移**）：新密码下限统一为 12 个字符，旧密码仍能登录；改密码后所有浏览器（包括当前这个）退出，3 秒后跳到登录页；登录页和设置页增加浏览器可识别的用户名 `404-probe`；续费弹窗左下角增加“去续费 ↗”按钮（无网址时隐藏）；弹窗去掉右上角 ×，点外面或按 Esc 关闭，改过内容时先问“放弃修改？”，保存中不能关闭；修复手动添加 Agent 成功后弹窗关不掉。
> v1.3.0 Stable（**数据库 schema 37 → 38，升级前请先备份数据库，升级后不能降回 v1.2.x；恢复旧 Server 须用与旧版本匹配的升级前备份**）：新增独立的**设置页**（面板 ⚙）——检查新版本、**修改管理员密码**、**YouTube 无广告地区名单**（默认就是原来的 15 个，可以改、可以“恢复默认 15 个”）、关于；新增命令行重置密码 `404-probe-install web-password reset`；左侧分组改为自定义分组 / 国家/地区 / 状态 / YouTube 无广告地区四块，都能折叠；套餐可填**续费网址**，“续费”弹窗可一键跳转，设备列表在 7 天内续费或已过续费日时显示“去续费 ↗”；“标记已续费”改名为“续费”。本版只改 Server 和面板，Agent 没有功能变化。
> v1.2.1 Stable（只修 bug，**未新增数据库迁移**；从 v1.2.0 升级 schema 保持 37，从 v1.1.2 升级时请先备份数据库，安装器会执行 v1.2.0 引入的 schema 36 → 37 迁移，升级后不能降回 v1.1.2，恢复旧 Server 须用与旧版本匹配的升级前备份）：Agent 的公网 IP 检测在 ipify 失败时依次改用 icanhazip、Cloudflare（Agent 现在会在需要时访问这三家服务），详情显示检测失败的原因和成功时“来自哪个网站”；只有 IPv4 的机器，IPv6 显示“不可用 · 无路由”；同版本时“升级…”按钮变灰；详情显示 Agent 升级失败的原因。
> v1.2.0 Stable：新增 Agent **磁盘故障检测**（每分钟在 Agent 数据目录写入并读回一个小文件，盘出错时卡片标红、左侧“需要关注”新增“磁盘异常”）和 **YouTube 地区手动选择**（详情“管理 → YouTube 地区检测”；默认 15 个无广告地区（v1.3.0 起可在设置页修改），名单内显示红色，其余有效地区绿色）；面板升级 Agent 的下载改为“持续 60 秒低于 1 KB/s 才算卡住、整个升级任务的下载阶段共用 30 分钟总上限”（从下一次升级开始生效）；修复网络方块和延迟小图悬停提示框被裁掉等问题；安装器续传和卸载清理小改进。**数据库 schema 36 → 37，升级后不能降级。**
> 推荐 Debian 13（systemd）；Debian 12 仍能安装，但不再测试；Alpine 3.24.x OpenRC 仍可安装 Agent 基础功能，也不再测试；arm64 照常发布，但未经真机测试。
> 本版已提供网络状态页和网络评分、VPS 综合评分；Alpine 自动升级/回滚、安全观察、远程永久删除尚未提供，未确定发布版本。
> **本版支持从 v1.5.1 或 v1.5.0 升级**（schema 50）。数据库 schema 保持 50。更早版本会在改动任何文件之前被安装器拒绝，请先查阅中间版本发布说明中的支持起点。版本窗口只由安装器保证，手动替换二进制不保证。详情见 [v1.6.0 发布说明](RELEASE_NOTES_v1.6.0.md)“升级前必读”。
> **Agent 升级规则不变：先升级 Server，再从面板升级 Agent；Agent 只能升级到与 Server 完全相同的版本和构建，不能更高、不能回退，回退需重新安装。** Alpine / OpenRC 暂不支持面板升级。升级后请刷新面板。**Server 默认每 12 小时访问一次 `api.github.com` 检查新版本，可在面板 ⚙ 关闭**，见下方“新版本检查与外联”。详情见 [v1.6.0 发布说明](RELEASE_NOTES_v1.6.0.md)。

## 快速开始：安装与升级到 v1.6.0 Stable

在 Debian 13（推荐；Debian 12 仍能安装但不再测试）systemd 主机运行以下固定版本命令，按提示选择 Server 或 Agent。已有受支持 Server 会进入升级确认流程；已有 Agent 不会被这个命令自动升级。

```bash
curl -fsSL https://github.com/404-git-404/404-probe/releases/download/v1.6.0/install.sh | sudo PROBE_404_VERSION=v1.6.0 bash
```

无参数入口在新主机显示角色菜单（选择 Server），在已有 Server 上直接进入升级确认；不要追加 `server` 参数。在 root SSH 中可省略 `sudo`，使用 `curl -fsSL https://github.com/404-git-404/404-probe/releases/download/v1.6.0/install.sh | PROBE_404_VERSION=v1.6.0 bash`。

Server 新装需输入公开 HTTPS 地址并设置 Web 管理员密码（默认由安装器生成 43 个字符的随机密码，在终端显示一次，请立即保存；也可以选择自己输入，至少 12 个字符）；反向代理或 Cloudflare Tunnel 由你自行配置，安装器不管理 Tunnel。Agent 新装先在 Server 创建 Agent，复制显示一次的 enrollment 值，然后在 Agent 主机的隐藏提示中粘贴；不要把凭据放进命令、URL 或历史记录。

**现有 Server 升级（支持 v1.5.1 或 v1.5.0）：**在 Server 主机运行上面的同一命令，确认目标 v1.6.0。安装器先验证官方 installer、metadata、校验清单、候选身份、数据库与可用空间，再停止服务；保留配置、凭据、数据库、监听/域名设置及服务状态，并建立受保护的一致性备份与失败恢复事务。数据库 schema 保持 50。安装器在受保护备份之后执行必要的迁移，并做完整性校验。升级后不要直接换回旧二进制；恢复旧 Server 须用与旧版本匹配的一致性数据库、配置和密码文件。**Web 修改的密码保存在数据库中。恢复旧数据库备份后，如果密码哈希文件仍与该备份记录匹配，会使用备份中的 Web 密码；若备份中尚无 Web 凭据，则使用密码文件。若备份后曾用命令行重置或由 root 更换密码文件，启动时会采用当前文件里的密码。恢复时应配套核对数据库与 `/etc/404-probe/web-password.hash`；忘记密码可用 `404-probe-install web-password reset` 重置。**窗口外的 Server 或 schema 49 及更早的数据库会在停服务、备份之前被拒绝，请按提示用中间版本的官方安装器逐步升级。版本窗口只由安装器保证，手动替换二进制不在保证范围内。**先升级 Server，再升级 Agent：**Server 升级完成后，可在面板中升级 Agent。

**现有 Agent，且 Updater 正常：**先升级 Server，再登录 Web，打开设备管理中的升级操作。唯一目标与当前 Server 的版本及构建完全相同；只有更低版本的 Agent 可以升级，同版本显示“这台机器已与面板版本相同，无需升级”且“升级…”按钮变灰，更高版本禁止回退，回退需重新安装。Server 为 RC/Beta 时仍需在当前单台 Agent 操作中显式确认，并保留原有能力门禁。仅在线、未暂停/撤销、具有所需 updater 能力的受支持 Agent 可执行；逐台核对健康版本上报，失败由 updater 恢复升级前安装。打开对话框不再连接 GitHub；实际升级仍需 Updater 下载并验证对应的正式发布资产。Web 路径替换 Agent 二进制；如果主机上已有管理脚本 `404-probe-install`，会一并更新它（没有则不新建，也不会自动开启 root 采集，需要时在主机上运行 `sudo 404-probe-install setup-root-collector`）。v1.1.0 不再提供 v1.0.1 时代的本地迁移入口 `upgrade-agent`。对于 v1.0.1 及更早、未具备 V2 升级能力的 Agent，若面板因升级服务或升级协议条件禁用升级，会提示在机器上重新安装；其他情况以面板具体提示为准。旧 Agent 的监控上报仍兼容，本版不做最低 Agent 版本拒绝。当 Agent 明确报告当前系统不支持面板升级时（例如本次验证的 Alpine v1.0.10），详情只显示“不支持从面板升级”的说明；更早且未报告升级服务健康的 Agent 可能显示含 Alpine/OpenRC 提醒的通用排查文案，监控上报不受影响。v1.2.0 起，Updater 下载规则为“持续 60 秒低于 1 KB/s 才算卡住、整个升级任务的下载阶段共用 30 分钟总上限”；由 v1.1.2 的 Updater 执行的首次升级仍按单次请求 2 分钟、下载阶段合计 3 分钟，对这次升级，面板的“最长等待 30 分钟”提示不适用；从 v1.2.0 的 Agent 升到本版时已使用新规则。下载超时后，Agent 会继续运行原版本，可以稍后从面板重试。

### 网络慢时的升级办法

GitHub 下载较慢时，可先准备本地资产，再在目标主机运行安装器：

1. 从同一个官方 GitHub release 下载 `install.sh`、`SHA256SUMS` 和对应架构（amd64 或 arm64）的 Server / Agent 文件，放进同一目录。**现有 Server 升级还必须下载 `RELEASE-METADATA.json`**；只需准备要安装的角色和架构，不必下载其他二进制。
2. 先计算 `SHA256SUMS` 自身的 SHA-256（`sha256sum SHA256SUMS`），以该 release 说明公布的值为准核对（也可以再与 GitHub 页面上资产旁显示的 sha256 互相印证）；然后在该目录执行 `sha256sum --check --strict --ignore-missing SHA256SUMS`，只检查已下载的文件。确认 `install.sh`、所选二进制，以及 Server 升级所需的 `RELEASE-METADATA.json` 均显示 `OK`；任一不符都不要继续。不要从其他版本混用文件。
3. 将下面的版本和目录换成实际值，保留原来的参数；现有 Server 升级使用无参数入口，不追加 `server`：

   ```bash
   sudo PROBE_404_VERSION=vX.Y.Z PROBE_404_LOCAL_ASSET_DIRECTORY=/absolute/path/to/assets bash /absolute/path/to/assets/install.sh
   ```

`PROBE_404_LOCAL_ASSET_DIRECTORY` 会跳过在线 installer 引导，从本地目录复制所需文件，仍校验二进制哈希；Server 升级还会严格核对 metadata、版本和提交，保留原有升级门槛、备份和失败恢复。它不会把已有 Agent 变成可本地升级的安装；已有 Agent 仍按上文先升级 Server、再从面板升级，Alpine 的限制也相同。安装器运行时不再替你在线核对本地 `install.sh`，因此第 2 步不能省略。

### Alpine

已有正常 Stable Updater 的 Agent 使用 Web 升级。Alpine 自动升级尚未提供，未确定发布版本，不要在现有 Alpine Agent 上把新装命令当作升级命令。

Alpine 3.24.x 新装仅选 Agent，并须预先具备完整 OpenRC 启动环境和 Bash、GNU coreutils/tar、util-linux、shadow、curl、CA；以 root 运行固定版本 installer。v1.6.0 不提供 Alpine Server，也不提供已装 Alpine Agent 的自动升级、安全观察或远程永久删除。

在满足上述条件的 Alpine 新主机上，以 root 执行（替换 Server HTTPS 地址，凭据仍在隐藏提示输入）：

```bash
curl -fsSL https://github.com/404-git-404/404-probe/releases/download/v1.6.0/install.sh | PROBE_404_VERSION=v1.6.0 bash -s -- agent --server 'https://probe.example.com'
```

### 新版本检查与外联

Server 默认访问 `api.github.com`，只读取本项目最新正式版的版本号；有新版本时面板底部提示“有新版本 vX.Y.Z · 说明”（只提示，不提供升级操作）。启用 Web 登录且没有近期成功检查缓存时，Server 启动后随机等待 1–10 分钟首次检查，成功后每 12 小时检查一次；重启或重新开启仍遵守最近成功检查的间隔。失败会退避重试，页面刷新只读缓存，不触发访问。请求使用固定 User-Agent: 404-probe-update-check 和通用 HTTP 请求头，不携带 Server 版本、地址、实例标识、Cookie 或凭据；GitHub 能看到出口 IP。未启用 Web 登录的 Server 不检查。

在设置页（面板 ⚙）的“检查新版本”里可以随时关闭或重新打开（勾选后立即保存），关闭后不再发出请求。开关和最近一次结果保存在与数据库同目录的 `update-check.json`（默认 `/var/lib/404-probe/update-check.json`，权限 0600，不含凭据）；文件不存在时默认开启，损坏或权限不对时按关闭处理。**v1.2.0 起，卸载 Server 时会同时删除该文件**（及 `.update-check-*.tmp` 临时文件）；此前用旧版安装器卸载留下的缓存，可用新版官方固定版本入口重新运行卸载清理，具体命令见 [docs/update-check-operations.md](docs/update-check-operations.md)。

### 域名后缀：本地入口与可复制命令

在 Server 主机使用已安装的管理 helper。后缀策略默认不开启；迁移不会自动信任父域。必须配置 HTTPS public origin。先运行菜单、选 **2** 添加第一个你控制的可注册根域，即开启后缀策略（没有 `enable` 子命令）：

```bash
sudo 404-probe-install domains
```

查看当前策略：

```bash
sudo 404-probe-install domains list
```

添加另一个根域（将 `example.com` 换为你的域名）：

```bash
sudo 404-probe-install domains add example.com
```

仅在需要移除某个根域时执行，不能移除最后一个：

```bash
sudo 404-probe-install domains remove example.com
```

仅在需要关闭后缀策略时执行，需本地确认：

```bash
sudo 404-probe-install domains disable
```

Registering `example.com` permits that root and any dot-delimited subdomain, but
not `evilexample.com` or `example.com.evil.example`. The request Origin must
still exactly match the current request's scheme, host, and effective port.
Cookies remain host-only, so a new subdomain requires a new login. Suffix changes
take effect immediately and persist in the Server database. Any actual add,
remove, or disable change invalidates all existing Web sessions and login tokens,
so administrators and users must log in again; a duplicate add is a no-op and
does not invalidate credentials. The last suffix cannot be removed; use
`domains disable` with local confirmation to return to the configured exact
origin.

如需跟随官方最新稳定版而非固定版本，可使用：

```bash
curl -fsSL https://raw.githubusercontent.com/404-git-404/404-probe/main/install.sh | sudo bash
```

For a Server, enter its public Web URL (for example, `https://probe.example.com`) and set the Web administrator password: by default the installer generates a random 43-character password, shows it once on the terminal (save it immediately; it cannot be shown again), or you can enter your own of at least 12 characters. The installer exposes `http://127.0.0.1:8080` as cloudflared's local origin, but 404-probe does not provision or manage Cloudflare Tunnel; Tunnel configuration remains external. Create each Agent's shown-once enrollment value on the Server:

```bash
sudo 404-probe-install enroll singapore-01
```

For an Agent, run the same installer and enter only the Server URL and the enrollment value. Agent names remain server-authoritative. Non-loopback connections require HTTPS. An enrollment value packages the Agent's permanent credential; it is shown once, but it is not a single-use bootstrap token. Paste it only into the installer's hidden prompt and clear any clipboard copy after use.

### One-click Agent install

In the panel choose "添加 Agent" → "一键安装", enter the Agent name, and copy the generated command. The registration token inside it is single-use, valid for 30 minutes, bound to that name, stored only as a hash, and can be revoked in the dialog until it is used. The command is shown once and cannot be displayed again after the dialog closes. It is only offered when the Server is a verified release build (not a development or dirty build). The installer then runs without a terminal:

```bash
curl -fsSL https://github.com/404-git-404/404-probe/releases/download/<version>/install.sh | PROBE_404_ROLE=agent PROBE_404_SERVER=<origin> PROBE_404_ENROLL_TOKEN=<token> PROBE_404_AGENT_NAME=<name> bash
```

`PROBE_404_ENROLL_TOKEN_FILE=<path>` may replace `PROBE_404_ENROLL_TOKEN`. Supplying only some of the variables is an error (the missing ones are listed), `PROBE_404_ROLE=server` is rejected because a Server must be installed interactively, and a machine that already has an Agent is refused before the token is used. The variables are written in front of `bash` on the right of the pipe, so they are bash's environment and appear in no process's argument list and in no `sudo` log; run the command as root (non-root users run `sudo -i` first), and the installer refuses to start otherwise without using the token. The version must already be published on GitHub. The token stays short-lived and single-use. The manual flow (an enrollment value pasted into a hidden prompt) is unchanged.

### 更换管理员密码

**在 Web 上改：**打开设置页（面板 ⚙）→“修改密码”，输入当前密码和两遍新密码。新密码至少 12 个字符（按 Unicode 字符计，最多 1024 字节），不能含控制字符，不能和当前密码相同。改成功后所有浏览器（包括当前这个）都会退出，要重新登录；当前页面会在 3 秒后跳到登录页。当前密码输错会提示还剩几次，**同一登录会话累计 5 次旧密码错误会被退出登录；登录本身不锁定**，所以请使用强随机密码。Web 修改的密码保存在数据库中。恢复旧数据库备份后，如果密码哈希文件仍与该备份记录匹配，会使用备份中的 Web 密码；若备份中尚无 Web 凭据，则使用密码文件。若备份后曾用命令行重置或由 root 更换密码文件，启动时会采用当前文件里的密码。恢复时应配套核对数据库与 `/etc/404-probe/web-password.hash`；忘记密码可用 `404-probe-install web-password reset` 重置。

**用 root 在命令行里改（忘记密码时用这个）：**已安装的 Server（systemd）有两条路径，二选一。

1. 运行 `sudo 404-probe-install web-password reset`：按提示选择自己输入（至少 12 个字符，输入两次，不回显）或由安装器生成；它替换 `/etc/404-probe/web-password.hash`，并让正在运行的 Server 立即采用新密码，**不需要重启**，所有浏览器会话都会退出。
2. 手动替换密码哈希文件，然后重启 Server；Server 启动时发现文件被换过，就采用这个文件，并让所有浏览器退出：

```bash
# 1. 在交互终端里生成新密码的哈希：按提示输入两次（不回显），哈希只写进文件，不显示在终端
umask 077
/usr/local/bin/404-probe-server web password-hash > /etc/404-probe/web-password.hash.new
# 2. 设置属主和权限（只有服务账号可读，400 或 600 均可），再原子替换旧文件
chown 404-probe:404-probe /etc/404-probe/web-password.hash.new
chmod 400 /etc/404-probe/web-password.hash.new
mv -f /etc/404-probe/web-password.hash.new /etc/404-probe/web-password.hash
# 3. 重启 Server；所有已登录的会话会失效，需要用新密码重新登录
systemctl restart 404-probe-server
```

哈希文件的权限不能允许组或其他用户访问，否则 Server 拒绝启动。旧的、少于 12 位的密码应尽快更换（旧密码仍可登录，不受 12 位限制；改密码时输入的“当前密码”同样不受限制）。

## Build and test

```bash
go test ./...
go build -o 404-probe-agent ./cmd/agent
go build -o 404-probe-server ./cmd/server

mkdir -p build/linux-amd64 build/linux-arm64
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o build/linux-amd64/404-probe-agent ./cmd/agent
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o build/linux-amd64/404-probe-server ./cmd/server
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o build/linux-arm64/404-probe-agent ./cmd/agent
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o build/linux-arm64/404-probe-server ./cmd/server
```

### Linux CPU steal and disk I/O telemetry

New Agents report optional CPU steal and disk I/O fields. CPU steal is derived
from consecutive aggregate `cpu` lines in `/proc/stat`; the total includes only
user through steal, because `guest` and `guest_nice` are already accounted in
user and nice. Disk rates use the kernel-defined 512-byte sector counters from
`/proc/diskstats`. The collector selects non-pseudo entries from `/sys/block`
at the highest non-overlapping logical layer. A whole disk is selected when none
of its partitions backs a mapper; when only some partitions back LVM, dm-crypt,
or MD, the parent disk is excluded and unmapped sibling partitions are counted
beside the highest holder device. Nested holders likewise contribute only their
topmost device. Read/write rates are summed across that selected set; busy
percentage is the maximum `io_ticks`
fraction of any selected device and therefore describes the most-busy disk, not
physical saturation or remaining performance.

The first sample, a counter rollback, restart, unreadable kernel files, or any
change to the selected device set rebuilds the affected baseline and reports
that metric as unknown. CPU and disk baselines are independent, so an unavailable
disk topology does not suppress CPU steal (and vice versa). Older Agents omit the
fields and remain compatible. These fields were introduced with schema 24;
the current v1.6.0 Server supports upgrades from v1.5.1 or v1.5.0 (schema 50).
Preserve the protected upgrade backup and do not directly downgrade the migrated database.

## 历史升级说明：V0.9（不是当前 v1.6.0 命令）

V0.9 adds local sing-box REALITY security observability. A root-only, fixed-purpose daily systemd oneshot reads only `sing-box.service` journal JSON, stores its cursor and private outbox under `/var/lib/404-probe-security/private`, and exports bounded aggregate batches under `/var/lib/404-probe-security/export`. The normal locked `404-probe` Agent can read those aggregates but cannot read the private cursor/outbox, write the export, invoke arbitrary journal queries, or perform firewall/ban actions. It uploads only canonical source IP, counts, time bounds, and typed classifications; raw journal messages and ports never leave the host.

First upgrade an existing V0.8 Agent through the Web UI. Because remote upgrade deliberately replaces only the verified Agent binary and cannot install a new root helper, enable the V0.9 collector once on each Agent host with the version-pinned installer:

```bash
curl -fsSL https://github.com/404-git-404/404-probe/releases/download/v0.9.0/install.sh | sudo bash -s -- setup-security
```

`setup-security` is local-only, idempotent, and fails closed unless the existing binary, unit, private environment, service account, and the exact verified target release build pass validation. The historical command above targets V0.9.0; after upgrading an Agent to v1.0.0, use the matching v1.0.0 entry point instead:

```bash
curl -fsSL https://github.com/404-git-404/404-probe/releases/download/v1.0.0/install.sh | sudo PROBE_404_VERSION=v1.0.0 bash -s -- setup-security
```

This Debian/systemd-only step preserves Agent identity, credential, Server URL, and epoch state; adds only the fixed Security paths and units; checks the generated aggregate is readable but not writable by the Agent; and restores changed files if setup fails. Fresh supported Debian Agent installs include it automatically. It is not supported on Alpine v1.0. A dashboard status of `Setup required` means this local step is still needed.

Stop the Server and back up its database before first opening it with V0.9. The migration advances schema V9 to V10 by adding negotiated Security capability and immutable, idempotent batch history. Security batches are retained for 30 days; existing telemetry retention behavior is unchanged. Do not downgrade a migrated database.

```bash
sudo systemctl stop 404-probe-server
sudo cp -a /var/lib/404-probe/404-probe.db /var/lib/404-probe/404-probe.db.pre-v0.9
sudo ./404-probe-server agent list --db /var/lib/404-probe/404-probe.db
```

Collection is cursor-based and crash-safe. Each run is bounded to 100,000 lines, 64 MiB, 90 seconds, 4,096 tracked IPs, and 100 uploaded sources. Partial input, truncation, invalid cursors, malformed trusted fields, and delivery coverage gaps are surfaced explicitly instead of being presented as complete data. See `RELEASE_NOTES_v0.9.md` for thresholds, trust boundaries, and limitations.

## Upgrade to V0.8

V0.8 introduces version reporting and a narrowly scoped Agent updater. A V0.7 Agent cannot receive the first upgrade remotely because it has neither the protocol nor the privileged updater. Bootstrap each existing Agent locally with the V0.8 installer; it preserves the Agent ID, credential, Server URL, epoch, and optional local Clash configuration:

```bash
curl -fsSL https://github.com/404-git-404/404-probe/releases/download/v0.8.0/install.sh | sudo bash -s -- agent --server 'https://probe.example.com'
```

The installer recognizes a complete supported V0.7 installation, stages and verifies V0.8 before stopping it, installs the updater service, and rolls back to the previous Agent binary if authentication does not recover. Partial or unrecognized installations fail closed. After this local bootstrap, later eligible releases can be requested from the authenticated Agent card in the Web UI.

Stop the Server and back up the database before opening it with the V0.8 binary. V0.8 migrates schema V6 to V7 by adding Agent version/capability fields and a dedicated upgrade-operation table; schemas newer than the binary supports are rejected.

```bash
sudo systemctl stop 404-probe-server
sudo cp -a /var/lib/404-probe/404-probe.db /var/lib/404-probe/404-probe.db.pre-v0.8
sudo ./404-probe-server agent list --db /var/lib/404-probe/404-probe.db
```

The first V0.8 report remains V0.7-compatible. The Agent sends version and updater capability only after the Server advertises support, so older Servers reject no new fields. Paused, offline, revoked, bootstrap-required, development, dirty, same-version, and downgrade cases cannot start an upgrade.

The updater is a separate root service on `/run/404-probe/agent-updater.sock`; the normal Agent remains the locked `404-probe` user. It accepts only typed start/status/healthy requests for a fixed operation and target version. It downloads only official GitHub Release assets over HTTPS. A strict `RELEASE-METADATA.json` binds the canonical version and release commit to one fixed platform asset and digest; `SHA256SUMS` and the actual candidate must agree with that digest. The updater reads Go build information statically and never executes a candidate during verification. It then atomically swaps the fixed Agent binary, waits for a healthy authenticated version report, and rolls back on failure. V0.8 does not accept custom URLs, paths, commands, batch operations, reboot requests, automatic updates, or downgrades. See `RELEASE_NOTES_v0.8.md` for the trust boundary and operational details.

Revoking an Agent preserves its telemetry, schedules, jobs, results, and upgrade history. Back up the database first and do not downgrade a database after it has migrated.

## Configure Web authentication

The Web UI and its read APIs are disabled unless an independent administrator password hash and public origin are configured. Generate an Argon2id hash with a new password of at least 12 characters (existing hash files keep working). On a terminal the command asks twice without echoing; with piped stdin it reads one line. It writes only the hash to stdout:

```bash
install -d -m 700 "$PWD/run/server"
umask 077
./404-probe-server web password-hash > "$PWD/run/server/web-password.hash"
chmod 600 "$PWD/run/server/web-password.hash"
```

The browser receives only an opaque `HttpOnly`, `Secure`, `SameSite=Strict` session cookie. Web sessions expire after 30 minutes idle or 12 hours total and are invalidated by logout or Server restart. There is no login lockout: a wrong password never blocks later attempts (so nobody can lock the administrator out behind a tunnel or proxy). Brute force is limited by the strong password and by at most 2 concurrent password-hash checks; a request that finds both slots busy gets `429` with `Retry-After: 1` and no hashing is done. The password hash and session boundary are independent from the Control token: never put a Control token in browser storage, JavaScript, HTML, a URL, or a Web request.

Production deployments must provide an exact HTTPS origin and terminate TLS at the public edge. Bind the Server to loopback when a reverse proxy is used. Plain HTTP Web login requires both an explicit exception and a loopback public origin and is only for local development.

After login, the dashboard uses only the authenticated Web surface:

```text
GET /api/v1/web/agents
GET /api/v1/web/agents/{agent_id}
GET /api/v1/web/agents/{agent_id}/history?hours=24
GET /api/v1/web/events
GET /api/v1/web/version
GET /api/v1/web/schedules
GET /api/v1/web/schedules/{schedule_id}
GET /api/v1/web/jobs
GET /api/v1/web/jobs/{job_id}
POST /api/v1/web/agents
POST /api/v1/web/agents/{agent_id}/disable
POST /api/v1/web/agents/{agent_id}/enable
POST /api/v1/web/agents/{agent_id}/revoke
POST /api/v1/web/agents/{agent_id}/outbounds/switch
GET /api/v1/web/agents/{agent_id}/upgrade
POST /api/v1/web/agents/{agent_id}/upgrade
GET /api/v1/web/agents/{agent_id}/plan
PUT /api/v1/web/agents/{agent_id}/plan
POST /api/v1/web/settings/password
GET /api/v1/web/settings/youtube-ad-free-regions
PUT /api/v1/web/settings/youtube-ad-free-regions
```

The default Agent collection contains non-revoked Agents, including paused Agents. It accepts `status=online|offline|disabled|revoked` for an explicit state filter. The Schedule collection accepts `agent_id`, `enabled=true|false`, and `probe_type=http|tcp_connect|icmp_ping`. The Job collection accepts `agent_id`, `schedule_id`, `probe_type`, `status`, `success`, and the documented created/finished time bounds. Every collection accepts `limit=1..100` and an opaque endpoint/filter-bound `cursor`. History accepts `hours=1..720`.

These responses are `no-store` and use explicit browser-safe DTOs: agent tokens, the Control token, lease credentials, epochs, session IDs, report sequences, boot IDs, raw network counters, result hashes, and storage-only fields are not exposed. The SSE feed uses the same whitelist. Job collections expose only a bounded `result_summary`; Job detail exposes the target config, error text, and the complete typed probe or selector result. There is no separate Web Result resource.

Schedule targets, Job errors, and measurements are sensitive operational data visible only after Web authentication. The Web Schedule and Job surfaces are strictly read-only; legacy V0.1 browser data routes are unavailable, and Web JavaScript never calls `/api/v1/control/*`.

### V0.8 Web Agent lifecycle

`Add Agent` creates the same Agent ID and credential used by the existing CLI and Agent protocol. SQLite stores only the credential hash. The no-store creation response is the only retrieval path for the enrollment value: closing the result dialog clears it from the DOM, and list, detail, history, and SSE responses never expose it. There is no credential recovery API. Losing it requires revoking that Agent and creating a replacement.

The generated Linux install command contains only the configured Server origin and a version-pinned installer URL. It does not place the enrollment value in a URL, shell argument, or command history. The installer reads the value without echo from `/dev/tty`, validates the existing `404p1_` format, and writes the resulting credential only to the private Agent environment file.

`Remove Agent` means credential revocation and removal from the default active dashboard. It is not a hard delete, remote uninstall, or remote command. Historical telemetry, schedules, Probe Jobs, and Results remain queryable; the operation does not delete or cancel those records. It also does not remove software from the Agent host.

`Pause` temporarily rejects reports, discovery, and new work while retaining the credential and history. Queued selector switches expire instead of executing while paused. `Resume` re-enables that same Agent and credential. `Remove Agent` remains permanent: a revoked Agent cannot be resumed, and the Agent exits cleanly after the Server returns the revoked signal. The installed systemd unit uses `Restart=on-failure`, so crashes restart but this clean revoked exit does not.

To explicitly remove the software and private Agent state from its Linux host, run:

```bash
sudo 404-probe-install uninstall agent
```

Uninstall is intentionally destructive in v1.0: it shows the exact role and requires typing `DELETE 404-probe agent` (or `server`). For automation, pass the explicit `--confirm-delete-data` flag. Agent uninstall stops and disables the Agent, updater, and security collector, then removes their units, binary, credentials, selector metadata, epoch/security state, runtime files, managed candidates, and managed state directories. Server uninstall removes its service, binary, configuration, credentials, SQLite database (including WAL/SHM), and managed upgrade/rollback state. Both preserve systemd journal history and any unrecognized files, and neither removes sing-box or its configuration. The dedicated service account is removed only after its locked, non-interactive identity is verified and no recognized role or preserved directory remains.

The installed helper removes itself last. To retry after an interrupted or completed uninstall, use the official version-pinned entry point; the command is idempotent:

```bash
curl -fsSL https://github.com/404-git-404/404-probe/releases/download/v1.6.0/install.sh | sudo PROBE_404_VERSION=v1.6.0 bash -s -- uninstall agent --confirm-delete-data
```

Replace `agent` with `server` for the Server role. From v1.2.0, Server uninstall also removes `update-check.json` (the new-version check setting) and its `.update-check-*.tmp` files from the default state directory; a cache left behind by an older installer can be removed by running the v1.2.0 or later uninstall again; see [docs/update-check-operations.md](docs/update-check-operations.md). Local uninstall does not contact the Server or remove the Agent's Server-side telemetry; Web “permanent delete” is a separate tracked v1.0 operation.

All Web mutations require an authenticated Web session, the full canonical Origin admitted for the current request (with exact scheme, host, and effective port), `Sec-Fetch-Site: same-origin`, and the session CSRF token. Requests use bounded strict JSON bodies and no-store responses. The browser never receives the Control token.

Agent cards prioritize identity, availability, CPU/core count, RAM and disk usage, live network rates, and optional plan facts. Long Agent names use an ellipsis in the compact card and expose the complete name through the accessible label and tooltip. Swap, load, versions, report timestamps, YouTube region check, Security status, and maintenance controls remain available through detail/history or the compact management menu instead of competing with the primary overview. A disk-health badge appears on the card only when the Agent reports a current disk fault (red) or one within the past 7 days (orange).

Each Agent can store optional traffic, bandwidth, price, lifecycle-date, and IANA-timezone facts through the authenticated plan drawer. Traffic quantities retain the explicitly entered decimal or binary unit. Calendar cycles preserve the original anchor day (including month-end anchors) and use the plan timezone. Billing usage is derived only from accepted permanent network-counter deltas: duplicate or stale reports do not count twice, same-boot reconnects can recover their full monotonic delta, and reboots/resets or a crossed cycle boundary are marked partial rather than inventing history. A manual calibration sets an accounting boundary: if the next report delta spans that boundary, the ambiguous delta is conservatively skipped and coverage becomes partial; subsequent accepted deltas continue from the calibrated value. Plans without traffic accounting, including one-time purchases, retain their own date timezone.

## Start the server

The control API is optional. Its token must be 32 random bytes encoded as unpadded base64url, stored in a private regular file.

```bash
install -d -m 700 "$PWD/run/server"
export PROBE_404_DB="$PWD/run/server/404-probe.db"
export PROBE_404_CONTROL_TOKEN_FILE="$PWD/run/server/control.token"
export PROBE_404_WEB_PASSWORD_HASH_FILE="$PWD/run/server/web-password.hash"
umask 077
head -c 32 /dev/urandom | base64 | tr '+/' '-_' | tr -d '=\n' > "$PROBE_404_CONTROL_TOKEN_FILE"
chmod 600 "$PROBE_404_CONTROL_TOKEN_FILE"

./404-probe-server serve \
  --listen 127.0.0.1:8080 \
  --db "$PROBE_404_DB" \
  --offline-timeout 30s \
  --control-token-file "$PROBE_404_CONTROL_TOKEN_FILE" \
  --web-password-hash-file "$PROBE_404_WEB_PASSWORD_HASH_FILE" \
  --web-public-origin "https://probe.example.com"
```

Use HTTPS at the public edge. The Control token is a high-privilege administrator secret: the Control API can create network probes on connected Agents even though the `remote` CLI described below is read-only. Do not place this token in a URL, browser, shell argument, or log. Plain HTTP is intended only for loopback development.

## Register and start an agent

Keep the server running and use a second shell from the same directory for the remaining commands.

```bash
export PROBE_404_DB="$PWD/run/server/404-probe.db"
export PROBE_404_CONTROL_TOKEN_FILE="$PWD/run/server/control.token"
PROBE_404_AGENT_OUTPUT="$(./404-probe-server agent add singapore-01 --db "$PROBE_404_DB")"
printf '%s\n' "$PROBE_404_AGENT_OUTPUT"
PROBE_404_AGENT_ID="$(printf '%s\n' "$PROBE_404_AGENT_OUTPUT" | sed -n 's/^Agent ID: //p')"
PROBE_404_TOKEN="$(printf '%s\n' "$PROBE_404_AGENT_OUTPUT" | sed -n 's/^Token: //p')"
./404-probe-server agent list --db "$PROBE_404_DB"

install -d -m 700 "$PWD/run/agent"
export PROBE_404_AGENT_ENV="$PWD/run/agent/agent.env"
umask 077
printf '%s\n' \
  'PROBE_404_SERVER=http://127.0.0.1:8080' \
  "PROBE_404_AGENT_ID=$PROBE_404_AGENT_ID" \
  "PROBE_404_TOKEN=$PROBE_404_TOKEN" \
  "PROBE_404_STATE=$PWD/run/agent/epoch" \
  > "$PROBE_404_AGENT_ENV"

set -a
. "$PROBE_404_AGENT_ENV"
set +a
./404-probe-agent \
  --interval 10s \
  --job-interval 10s \
  --timeout 8s \
  --allow-insecure-http &
PROBE_404_AGENT_PID=$!
```

Remove `--allow-insecure-http` when `PROBE_404_SERVER` uses HTTPS.

## Zero-configuration sing-box selector discovery and switching

The Agent automatically probes the local Clash API at `http://127.0.0.1:9090` and publishes only the latest selector name, current choice, choices, discovery state, and timestamps. A manual loopback-only origin override is available through `PROBE_404_SING_BOX_CLASH_API`; credentials, paths, queries, fragments, and non-loopback hosts are rejected. Fresh installation asks for neither an API URL nor a secret.

Selector cards follow the top-level sing-box `outbounds` order when the root installer can safely extract it into `/etc/404-probe/selector-order.json`. The containing directory remains `root:404-probe` mode `0750`, so the low-privilege Agent can read the strict, secret-free tag list but cannot replace its directory entry or access the full sing-box configuration. On an unusual config layout, stale metadata, or missing/invalid metadata, discovery falls back to deterministic name order and the UI states that fallback.

For an existing Agent, first upgrade its binary through the Web UI, then run the matching version-pinned `install.sh selector-order /absolute/path/to/config.json` command on that Agent host. This verifies the installed build, preserves identity and service state, atomically installs the reviewed local helper, and creates the protected metadata. Afterward, refresh changed outbound order locally with `sudo 404-probe-install selector-order /absolute/path/to/config.json`; the next discovery interval picks it up without restarting the Agent.

The Clash API itself is not an exact substitute for this metadata. In the [official sing-box Clash API implementation](https://github.com/SagerNet/sing-box/blob/testing/experimental/clashapi/proxies.go), each group's `all` array comes from that group's own member list, while synthetic `GLOBAL.all` is built from all visible outbounds and then moves the default outbound ahead of its original position for dashboard compatibility. `/proxies` is serialized as an object. Consequently, neither surface reliably preserves the exact top-level selector order required here; the root-side narrow extraction remains the authoritative path.

404-probe does not support Clash API secrets. If the legacy `PROBE_404_SING_BOX_CLASH_SECRET` variable is present, only the sing-box integration fails closed; normal telemetry continues, and the Agent logs a fixed remediation message without reading or printing the value. Configure sing-box's Clash API without authentication and keep it bound to loopback.

After discovery, the authenticated Agent detail page shows the current selector and its allowlisted choices. v0.8.1 Server and Agent negotiate a dedicated outbound-only long-poll control lane which can carry only the fixed `singbox_selector_switch` operation. A v0.8.1 Agent talking to a v0.8.0 Server falls back to the existing 10-second Job claim lane; a v0.8.0 Agent continues to work with a v0.8.1 Server through that old lane.

The Server validates against the latest snapshot, then the Agent performs `GET /proxies`, validates the live selector and choice, sends the selector `PUT`, immediately reads back `GET /proxies`, and publishes an immediate verified snapshot. Re-selecting the current value is a successful no-op. SSE updates the detail page after the snapshot arrives. Not detected, authentication required, unavailable, stale, offline, paused, and revoked states disable control. This is not a generic shell, HTTP, configuration-editing, restart, scheduling, bulk-switch, or automatic-failover facility.

## Run one-shot probes

HTTP:

```bash
PROBE_404_JOB_OUTPUT="$(./404-probe-server probe run \
  --db "$PROBE_404_DB" \
  --agent-id "$PROBE_404_AGENT_ID" \
  --type http \
  --url https://example.com/ \
  --method GET \
  --expected-status 200 \
  --timeout 5s \
  --expires-in 5m)"
printf '%s\n' "$PROBE_404_JOB_OUTPUT"
PROBE_404_JOB_ID="$(printf '%s\n' "$PROBE_404_JOB_OUTPUT" | sed -n 's/^Job ID: //p')"
```

TCP connect:

```bash
./404-probe-server probe run \
  --db "$PROBE_404_DB" \
  --agent-id "$PROBE_404_AGENT_ID" \
  --type tcp_connect \
  --host example.com \
  --port 443
```

ICMP ping (requires an ICMP-capable agent platform and socket permissions):

```bash
./404-probe-server probe run \
  --db "$PROBE_404_DB" \
  --agent-id "$PROBE_404_AGENT_ID" \
  --type icmp_ping \
  --target 1.1.1.1 \
  --count 4
```

List recent jobs and inspect one job/result:

```bash
./404-probe-server probe list \
  --db "$PROBE_404_DB" \
  --agent-id "$PROBE_404_AGENT_ID" \
  --limit 20

./404-probe-server probe get "$PROBE_404_JOB_ID" \
  --db "$PROBE_404_DB"
```

## Manage fixed-interval schedules

Intervals must be between 30 seconds and 7 days.

```bash
PROBE_404_SCHEDULE_OUTPUT="$(./404-probe-server schedule add \
  --db "$PROBE_404_DB" \
  --agent-id "$PROBE_404_AGENT_ID" \
  --name homepage \
  --type http \
  --url https://example.com/ \
  --method GET \
  --expected-status 200 \
  --timeout 5s \
  --interval 1m)"
printf '%s\n' "$PROBE_404_SCHEDULE_OUTPUT"
PROBE_404_SCHEDULE_ID="$(printf '%s\n' "$PROBE_404_SCHEDULE_OUTPUT" | sed -n 's/^Schedule ID: //p')"

./404-probe-server schedule list \
  --db "$PROBE_404_DB" \
  --agent-id "$PROBE_404_AGENT_ID"

./404-probe-server schedule disable "$PROBE_404_SCHEDULE_ID" --db "$PROBE_404_DB"
./404-probe-server schedule enable "$PROBE_404_SCHEDULE_ID" --db "$PROBE_404_DB"
./404-probe-server schedule delete "$PROBE_404_SCHEDULE_ID" --db "$PROBE_404_DB"
```

## Observe a server remotely

The explicit `remote` namespace is a read-only Control API client. It never opens SQLite and does not provide remote `run`, `add`, `enable`, `disable`, `delete`, or `revoke` operations. Existing commands using `--db` remain the local compatibility and management path; their filters intentionally do not match every remote filter in V0.3.

The remote client accepts the Control credential only through `--control-token-file`. The file must contain the same canonical 32-byte unpadded base64url token accepted by `serve`, must be a regular file, and on Unix must not be accessible by group or other users.

Set the HTTPS origin and the private token file available on the administrator machine:

```bash
export PROBE_404_SERVER=https://probe.example.com
export PROBE_404_CONTROL_TOKEN_FILE="$PWD/run/admin/control.token"
chmod 600 "$PROBE_404_CONTROL_TOKEN_FILE"
```

`--server` must be an origin such as `https://host` or `https://host:port`; credentials, path prefixes, queries, and fragments are rejected. The client uses the system CA store and normal hostname verification. It refuses every redirect, has a fixed 15-second total timeout, accepts at most 2 MiB of JSON response data, and does not retry.

For local development only, loopback HTTP requires an explicit exception:

```bash
./404-probe-server remote agent list \
  --server http://127.0.0.1:8080 \
  --allow-insecure-http \
  --control-token-file "$PROBE_404_CONTROL_TOKEN_FILE"
```

`--allow-insecure-http` does not permit private-LAN or other non-loopback HTTP servers.

### Remote Agent queries

```bash
./404-probe-server remote agent list \
  --server "$PROBE_404_SERVER" \
  --control-token-file "$PROBE_404_CONTROL_TOKEN_FILE" \
  --status online \
  --limit 50

./404-probe-server remote agent get "$PROBE_404_AGENT_ID" \
  --server "$PROBE_404_SERVER" \
  --control-token-file "$PROBE_404_CONTROL_TOKEN_FILE" \
  --json
```

The read-only remote CLI accepts `online`, `offline`, or `revoked` for `--status`. Paused Agents remain visible through the authenticated Web UI.

### Remote Schedule queries

```bash
./404-probe-server remote schedule list \
  --server "$PROBE_404_SERVER" \
  --control-token-file "$PROBE_404_CONTROL_TOKEN_FILE" \
  --agent-id "$PROBE_404_AGENT_ID" \
  --enabled true \
  --probe-type http \
  --limit 50

./404-probe-server remote schedule get "$PROBE_404_SCHEDULE_ID" \
  --server "$PROBE_404_SERVER" \
  --control-token-file "$PROBE_404_CONTROL_TOKEN_FILE" \
  --json
```

`--enabled` accepts `true` or `false`; `--probe-type` accepts `http`, `tcp_connect`, or `icmp_ping`. Schedule detail contains its probe target/configuration and is sensitive operational data.

### Remote Probe queries

```bash
./404-probe-server remote probe list \
  --server "$PROBE_404_SERVER" \
  --control-token-file "$PROBE_404_CONTROL_TOKEN_FILE" \
  --agent-id "$PROBE_404_AGENT_ID" \
  --schedule-id "$PROBE_404_SCHEDULE_ID" \
  --probe-type http \
  --status finished \
  --success false \
  --limit 50

./404-probe-server remote probe get "$PROBE_404_JOB_ID" \
  --server "$PROBE_404_SERVER" \
  --control-token-file "$PROBE_404_CONTROL_TOKEN_FILE" \
  --json
```

Probe filters are:

- `--agent-id` and `--schedule-id`;
- `--probe-type http|tcp_connect|icmp_ping`;
- `--status queued|leased|finished|expired`;
- `--success true|false`;
- `--created-after`, `--created-before`, `--finished-after`, and `--finished-before`, expressed as positive Unix millisecond timestamps.

An after timestamp must be lower than its matching before timestamp. Success and finished-time filters may be combined only with `--status finished` or with no status filter. Probe list output contains only a bounded result summary; `remote probe get` returns the complete typed HTTP, TCP, or ICMP measurement and sensitive target configuration. There is no separate `/results` resource.

### Pagination and JSON output

Every remote list command requests exactly one page. The default limit is 50 and the accepted range is 1 through 100. If the table has another page, it ends with:

```text
next_cursor: <opaque cursor>
```

Pass that value back with the same command and filters:

```bash
./404-probe-server remote probe list \
  --server "$PROBE_404_SERVER" \
  --control-token-file "$PROBE_404_CONTROL_TOKEN_FILE" \
  --status finished \
  --limit 50 \
  --cursor "$PROBE_404_NEXT_CURSOR"
```

Cursors are opaque and are bound to their endpoint and filters. The CLI does not decode them and does not provide `--all` or automatic pagination. With `--json`, a list retains the pagination envelope:

```json
{"items":[],"next_cursor":null}
```

A `get --json` command emits one allowlisted resource object. Normal table/JSON output and `next_cursor` are written to stdout; errors are written to stderr with a nonzero exit status.

### Remote diagnostic workflow

Use the read path from broad state to the typed result without SSH or direct SQLite access:

```bash
./404-probe-server remote agent list --server "$PROBE_404_SERVER" --control-token-file "$PROBE_404_CONTROL_TOKEN_FILE" --status offline
./404-probe-server remote schedule list --server "$PROBE_404_SERVER" --control-token-file "$PROBE_404_CONTROL_TOKEN_FILE" --agent-id "$PROBE_404_AGENT_ID"
./404-probe-server remote probe list --server "$PROBE_404_SERVER" --control-token-file "$PROBE_404_CONTROL_TOKEN_FILE" --agent-id "$PROBE_404_AGENT_ID" --status finished --success false
./404-probe-server remote probe get "$PROBE_404_JOB_ID" --server "$PROBE_404_SERVER" --control-token-file "$PROBE_404_CONTROL_TOKEN_FILE" --json
```

Agent hostnames, internal addresses, probe targets, errors, and measurements are sensitive operational data even when they are not credentials. Do not expose remote output publicly or place the Control token in a browser; V0.7 Web authentication uses a separate password and server-side session boundary.

## Capacity runbook

V0.7 continues the existing behavior of keeping Probe Jobs and Results without automatic retention or purge. Fixed-interval schedules therefore grow the SQLite database continuously. Check capacity regularly on the Server host:

```bash
du -h "$PROBE_404_DB"

sqlite3 -readonly "$PROBE_404_DB" \
  "SELECT 'agents', COUNT(*) FROM agents
   UNION ALL SELECT 'schedules', COUNT(*) FROM probe_schedules
   UNION ALL SELECT 'jobs', COUNT(*) FROM probe_jobs
   UNION ALL SELECT 'results', COUNT(*) FROM probe_results;"
```

Back up the database before maintenance. V0.7 does not include a purge command or supported manual-deletion recipe; retention, archival, and downsampling remain future work.

## Control credential incident response

If the Control token may have leaked, treat the event as administrator credential compromise. Stop the Server, generate a new canonical token into a new `0600` regular file, replace the configured token file, and restart the Server so it loads the new token. The old token remains valid until that restart. Review Server access logs and probe activity without copying Authorization values into tickets or chat. V0.7 does not provide token rotation, multiple concurrent Control tokens, RBAC, or an audit-log subsystem.

## Optional Control API

Prefer the `remote` CLI for read operations because it keeps the token out of command-line arguments and enforces the current transport policy. Direct API clients authenticate with `Authorization: Bearer <control-token>` and must apply equivalent HTTPS and secret-handling controls.

The read plane is:

```text
GET /api/v1/control/agents
GET /api/v1/control/agents/{agent_id}
GET /api/v1/control/schedules
GET /api/v1/control/schedules/{schedule_id}
GET /api/v1/control/jobs
GET /api/v1/control/jobs/{job_id}
```

All Control responses use `Cache-Control: no-store`. Authentication is checked before query validation. Collections use stable `(created_at DESC, id DESC)` keyset pagination, a default limit of 50, a maximum limit of 100, and endpoint/filter-bound cursors. Agent collections accept `status`; Schedule collections accept `agent_id`, `enabled`, and `probe_type`; Job collections accept `agent_id`, `schedule_id`, `probe_type`, `status`, `success`, and the documented created/finished time bounds. Job collections expose only `result_summary`; Job detail exposes the complete typed measurement. Dedicated response DTOs exclude token hashes, lease credentials, Agent epoch/session fencing data, result hashes, and raw storage fields.

The following direct API examples include both reads and trusted-administrator writes. Writes remain intentionally unavailable through the read-only `remote` CLI. Create a private curl header file so the token is not included directly in curl's arguments:

```bash
PROBE_404_CONTROL_BASE=http://127.0.0.1:8080
PROBE_404_CONTROL_JOB_ID="$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')"
PROBE_404_CONTROL_AUTH_HEADER_FILE="$PWD/run/server/control-auth.header"
umask 077
printf 'Authorization: Bearer %s\n' "$(cat "$PROBE_404_CONTROL_TOKEN_FILE")" > "$PROBE_404_CONTROL_AUTH_HEADER_FILE"
chmod 600 "$PROBE_404_CONTROL_AUTH_HEADER_FILE"
trap 'rm -f "$PROBE_404_CONTROL_AUTH_HEADER_FILE"' EXIT

curl --fail-with-body \
  -H @"$PROBE_404_CONTROL_AUTH_HEADER_FILE" \
  "$PROBE_404_CONTROL_BASE/api/v1/control/agents?limit=50"

curl --fail-with-body \
  -H @"$PROBE_404_CONTROL_AUTH_HEADER_FILE" \
  "$PROBE_404_CONTROL_BASE/api/v1/control/jobs?agent_id=$PROBE_404_AGENT_ID&status=finished&limit=50"

curl --fail-with-body \
  -X PUT "$PROBE_404_CONTROL_BASE/api/v1/control/jobs/$PROBE_404_CONTROL_JOB_ID" \
  -H @"$PROBE_404_CONTROL_AUTH_HEADER_FILE" \
  -H 'Content-Type: application/json' \
  --data "{\"agent_id\":\"$PROBE_404_AGENT_ID\",\"probe_type\":\"tcp_connect\",\"config\":{\"host\":\"example.com\",\"port\":443},\"timeout_ms\":5000,\"expires_in_seconds\":300}"

curl --fail-with-body \
  -H @"$PROBE_404_CONTROL_AUTH_HEADER_FILE" \
  "$PROBE_404_CONTROL_BASE/api/v1/control/jobs/$PROBE_404_CONTROL_JOB_ID"

PROBE_404_CONTROL_SCHEDULE_ID="$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')"

curl --fail-with-body \
  -X PUT "$PROBE_404_CONTROL_BASE/api/v1/control/schedules/$PROBE_404_CONTROL_SCHEDULE_ID" \
  -H @"$PROBE_404_CONTROL_AUTH_HEADER_FILE" \
  -H 'Content-Type: application/json' \
  --data "{\"agent_id\":\"$PROBE_404_AGENT_ID\",\"name\":\"homepage\",\"probe_type\":\"http\",\"config\":{\"url\":\"https://example.com/\",\"method\":\"GET\",\"expected_status\":200},\"timeout_ms\":5000,\"interval_seconds\":60,\"enabled\":true}"

curl --fail-with-body \
  -H @"$PROBE_404_CONTROL_AUTH_HEADER_FILE" \
  "$PROBE_404_CONTROL_BASE/api/v1/control/schedules/$PROBE_404_CONTROL_SCHEDULE_ID"

curl --fail-with-body \
  -X DELETE \
  -H @"$PROBE_404_CONTROL_AUTH_HEADER_FILE" \
  "$PROBE_404_CONTROL_BASE/api/v1/control/schedules/$PROBE_404_CONTROL_SCHEDULE_ID"

rm -f "$PROBE_404_CONTROL_AUTH_HEADER_FILE"
trap - EXIT
```

## Revoke an agent

```bash
kill "$PROBE_404_AGENT_PID"
wait "$PROBE_404_AGENT_PID" || true
./404-probe-server agent revoke "$PROBE_404_AGENT_ID" \
  --db "$PROBE_404_DB"
```

## 设置页、左侧分组与续费网址（v1.3.0）

- **设置页**（面板 ⚙，独立页面）：检查新版本（勾选即保存）、修改管理员密码、YouTube 无广告地区名单、关于（版本、提交、数据库 schema 版本）。
- **左侧分组**：自定义分组、国家/地区、状态、YouTube 无广告地区四块并列，都能折叠（折叠状态只记在当前浏览器里，刷新后保持），去掉了“更多”；“需要关注”不折叠。YouTube 分组和判红用同一个口径：设置了手动地区的机器按手动地区归组，其余按自动检测结果，离线、暂停、检测过期或检测不出的归“未识别”。
- **续费网址**：设备详情的“套餐与续费”弹窗里可以填续费网址（只允许 http / https，不允许带用户名密码）；清除套餐时网址一并清除。“续费”弹窗（原“标记已续费”）里有“去续费 ↗”；设备列表在填了网址、且 7 天内续费或已过续费日时显示“去续费 ↗”。卡片不加按钮。

## Cloudflare R2 加密异地备份

在设置页打开**备份**，配置 R2 并保存浏览器生成的 age 私钥。Server 可以每天将数据库快照和配置加密上传。仅解密检查、安装恢复和 R2 下载用法见[备份与恢复说明](docs/r2-backup.md)。

## 网络质量与 YouTube 检测

- **网络质量**：每张 Agent 卡片有 3 个检测卡槽，目标由你自己填写（公网地址）；项目不再内置任何目标列表。每个卡槽可选内置或自定义的地区和 ISP 标签、4 个检测子项，检测频率 30–300 秒。总开关立即生效；“保存”只保存设置，不会开启检测。升级时保留现有配置。目标只允许公网地址，私网、环回、链路本地等地址会被 Agent 拒绝。需要 Agent 升级到 v1.0.5；更早的 Agent 显示“需升级 Agent”，资源监控不受影响。Alpine Agent 不提供网络质量检测。
- **卡片与告警**：机器、流量、网络三个模块可独立切换 A/B 面；头部“⇄”切换本卡三个模块，点击模块空白处切换单个模块，状态保存在浏览器本地。流量 A 面突出周期用量，B 面展示近 24 小时曲线。网络 A 面显示近 1 小时 TCP 四色方块（每格 3 分钟，只显示已结束的时段），右侧固定为 TCP 失败率；B 面显示 TCP/ICMP 曲线和双拉杆，移除标记条和底部图例，说明移至悬停提示。出站切换在屏幕中央对话框中完成。每卡慢连接门槛默认 500 ms，可设 50–3000 ms 的整数；持续且有足够证据才告警，条件不再满足时自动解除。灰色不是正常，长间隔检测可能漏过短故障；全局告警只看 IPv4 TCP。
- **周期流量**：本周期下行、上行，与套餐用量一起累计和重置；早期版本首次迁移尝试用最多 30 天分钟历史回填。“≈”表示回填，“*”表示只从标注时间起统计，不能视作完整周期的方向用量。
- **YouTube**：Agent 访问 YouTube 后判断地区。卡片和列表的 YouTube 标签显示“手动选择的地区”（有的话），否则显示自动检测的结果；地区在 Server 当前保存的无广告地区名单里时标红；默认名单为 AL、MD、AD、SM、MO、KH、LA、MV、MN、CI、MG、ET、RU、MM、CN，可在设置页修改。其余有效地区显示绿色。手动地区优先，不受离线、暂停或自动结果过期影响；没有手动地区时，离线、暂停、过期或无法识别的结果归“未识别”。分组和判红使用同一口径。被 Google 判为中国的 IP 显示红色“地区 CN”；遇到欧盟隐私同意页显示绿色“地区 EU”。**红色含义变了**：红色现在表示最终地区在 Server 当前保存的无广告地区名单中；设置了手动地区时按手动地区着色，详情仍分别显示手动值和自动检测结果；无有效地区时显示未知或过期。手动选择在设备详情“管理 → YouTube 地区检测”里设置或清除，与“出口地区”和套餐完全独立；名单可以在设置页（面板 ⚙）的“YouTube 无广告地区”里修改（默认名单见上，有“恢复默认 15 个”；点“保存”后才生效，所有浏览器看到的一样，卡片、列表、详情和左侧分组随之变化）。卡片上的 YouTube 标签没有悬停提示框，检测详情在“管理”里查看。
- **磁盘故障检测**（v1.2.0 起，需 Agent 升级到 v1.2.0）：Agent 每分钟在自己的数据目录写入并读回一个很小的探测文件（4 KB），并参考文件系统只读状态和内核的磁盘错误计数。写入或读回发生 I/O 错误、探测超过 30 秒仍未返回、检测到文件系统只读或 ext4 错误计数增加时标红：卡片、列表的磁盘列标红，左侧“需要关注”计入“磁盘异常”。探测 I/O 故障连续两次成功后解除，ext4 告警还受计数观察窗口影响。当前已恢复且近 7 天有故障记录时标橙，卡片显示“磁盘曾出错”；空间或 inode 满、SCSI 错误计数增加、探测偏慢或目录因配置不可写时，在详情显示灰色提示，不标红。详情“概览”显示原因和开始时间。v1.4.0 起，Agent 启动时若无法写入状态文件，将用现有凭据告警。面板在卡片和列表的磁盘区显示“磁盘故障 · Agent 无法启动”，计入底部“需要关注”，收到正常上报后自动清除。容器 Agent 只部分支持，旧版 Agent 显示“未检测（需升级 Agent）”，磁盘检测只在面板里显示，不发送推送。

## 第三方声明

本项目采用 [MIT 许可证](LICENSE)。

运行 `404-probe-server licenses` 或 `404-probe-agent licenses` 查看随二进制附带的第三方声明（也见仓库根目录的 `THIRD_PARTY_NOTICES.md`）。

## 致谢与数据来源

- 部分代码参考了 Komari（<https://github.com/komari-monitor/komari> 和 <https://github.com/komari-monitor/komari-agent>，MIT 许可）。许可证文件已随代码保留：`internal/storage/network_quality_KOMARI_LICENSE.txt`、`internal/server/traffic-recent-LICENSE.txt`，OpenRC 部分的第三方声明见 `docs/os1b-openrc-third-party-notices-20261004.md`。

## 升级服务排查

升级按钮停用时，请按[升级服务排查文档](docs/updater-troubleshooting.md)检查，保留原配置和历史。
