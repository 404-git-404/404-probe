# 迁移 404-probe Server

1. 在旧 Server 的面板「设置 → 备份」保存 R2 连接信息和 age 公钥，确认私钥可用。准备能在新机器上使用的面板域名、TLS 证书和反向代理配置。两台机器应有不同的 `/etc/machine-id`。
2. 停止旧 Server，随即上传最后一份备份。记下命令输出中的完整 R2 对象名和字节数。

   ```sh
   sudo systemctl stop 404-probe-server.service
   sudo 404-probe-install backup-now
   ```

   OpenRC 使用 `sudo rc-service 404-probe-server stop`。如命令提示未配置 R2，启动旧 Server 完成面板配置，再重新停止并备份。
3. 新机器最好是没有安装 Agent 的全新机器。如果它已经装了独立 Agent，先在这台机器上卸载，**不要**在面板删除这台设备：

   ```sh
   sudo 404-probe-install uninstall agent --confirm-delete-data
   ```

   在新机器安装同版本或支持该备份 schema 的 404-probe Server。保持原面板域名作为公开地址，配置证书和反向代理。systemd 安装可在新机器的面板恢复。切换 DNS 前，可在操作电脑上临时将原域名解析到新机器。使用 Cloudflare Tunnel 时，请按下方 Tunnel 小节操作。

   **必须用备份来源 Server 的 Web 地址访问新面板**（协议、域名和端口都要一致）。如果通过其他地址（例如本机端口转发）恢复，恢复仍可完成，但页面会停在「恢复中…」，后续请求返回 403。此时换回原地址，用备份里的面板密码重新登录即可。

   1. 登录新 Server，在「设置 → 备份」保存旧 Server 使用的 R2 连接信息及对象前缀。
   2. 在「恢复」中点「列出备份」，选择第 2 步上传的最后一份备份，粘贴对应的 age 私钥。
   3. 点「恢复」后再点一次确认，等待下载、校验和重启。回到登录页后用备份里的面板密码登录。

   面板打不开或使用 OpenRC 时，运行下列命令。将 age 私钥及 R2 配置 JSON 存为仅 root 可读的 0600 文件。JSON 包含 `endpoint`、`bucket`、`access_key_id`、`secret_access_key` 四项。

   ```sh
   sudo 404-probe-install database restore-backup \
     --key /secure/backup.agekey \
     --from-r2 '完整的 R2 对象名，包括前缀' \
     --r2-config /secure/r2.json
   ```

   命令验证 SQLite 完整性后要求输入 `RESTORE`。两种恢复方式都会保全新机器覆盖前的数据库和配置，按服务配置的监听地址启动并检查 Server，并暂停定时备份。暂停期间手动 `sudo 404-probe-install backup-now` 仍然可用。用命令行恢复本地文件时传入 `--file /secure/backup.tar.zst.age`。详见 [异地备份与恢复](r2-backup.md)。
4. 用域名解析覆盖或测试请求验证新 Server 的 HTTPS 和面板登录，再把原域名的 DNS 指向新机器。待 Agent 重新连上后，核对设备数量、组和标签、网络目标、套餐、事件及历史图表。
5. 新机器需要监控本机时，在恢复后执行 `sudo 404-probe-install setup-local-agent`。Server 的本机 Agent 会成为一台带「Server」徽章的设备，徽章和删除保护随之移到新机器。如果新机器原来装过独立 Agent，那台设备会显示离线；不需要它的历史时，在面板对它使用「彻底删除」。确认 R2 连接和下一次定时备份，根据需要在面板重新启用备份。
6. 验收前保留旧 Server 的数据和最后一个备份对象。需要回退时先停新 Server，再将 DNS 指回旧机器并启动旧 Server。若新 Server 已写入需要保留的记录，先备份新 Server，再决定如何恢复。验收完成后再退役旧机器并清理两端临时凭据文件。恢复会在新机器上留下 `/var/lib/404-probe-backup-recovery/`，其中是覆盖前的数据库、`control.token` 和密码哈希；验收完成后用 `sudo rm -rf /var/lib/404-probe-backup-recovery` 手动删除。卸载 Server 时，只有带上 `--confirm-delete-data` 才会一并删除这个目录。

## 使用 Cloudflare Tunnel 时

沿用原 Tunnel 和公网域名，不改公网 DNS。**先恢复并登录核对数据，再让新机器接收流量。** 下面以 systemd 和指向新机器本地 HTTP 监听地址的 Tunnel 为例。开始前按上文第 1 步准备备份，确认能直接 SSH 到两台机器。

1. 在新机器按上文第 3 步安装 Server，Web 公开地址填写原面板的完整 HTTPS 地址。核对 Server 的监听地址和端口与 Tunnel 的 Service URL 一致。**暂不安装或启动新连接器**，获取连接器安装命令后也先不要执行，有些安装命令会直接启动服务。若新机器已有该服务，先执行 `sudo systemctl disable --now cloudflared`。

2. 在旧机器停止 Server，上传最后一份备份，记下完整 R2 对象名和字节数。旧 Server 保持停止。

   ```sh
   sudo systemctl stop 404-probe-server.service
   sudo 404-probe-install backup-now
   ```

3. 在操作电脑上开一个终端，替换尖括号里的占位符。选一个空闲的本地端口，远端填新 Server 实际监听的 HTTP 端口。保持 SSH 窗口打开。

   ```sh
   ssh -N -o ExitOnForwardFailure=yes -p <SSH端口> -L 127.0.0.1:<本地转发端口>:127.0.0.1:<新Server监听端口> <用户名>@<新机器地址>
   ```

   面板校验协议、域名和端口。直接打开转发端口会使用错误的 Web 地址。只在操作电脑的 hosts 文件里临时加入 `127.0.0.1 <原面板域名>`，并用本地 HTTPS 反向代理把原地址转到 SSH 端口。下面用 Caddy 举例，操作电脑需能监听原 HTTPS 端口，并信任本机 Caddy 的[本地证书机构](https://caddyserver.com/docs/caddyfile/directives/tls#internal)。将以下内容保存为 `Caddyfile.migration`，原地址没有显式端口时省略 `:<原HTTPS端口>`。

   ```caddyfile
   {
       auto_https disable_redirects
   }
   https://<原面板域名>:<原HTTPS端口> {
       bind 127.0.0.1
       tls internal
       reverse_proxy 127.0.0.1:<本地转发端口>
   }
   ```

   在另一个终端执行 `caddy run --config Caddyfile.migration --adapter caddyfile`。浏览器打开**原面板地址**，确认连接到本机代理且证书有效。若无法使用本地 HTTPS 代理，可按上文第 3 步在新机器命令行恢复并核对数据库，保持新连接器停用直到验证完成。

4. 用新安装时的密码登录，进入「设置 → 备份」，保存原 R2 连接信息及对象前缀。在「恢复」点「列出备份」，核对最后一份备份的对象名和大小，粘贴对应的 age 私钥，确认恢复。等 Server 重启后用**备份里的密码**重新登录，核对设备、分组、网络目标和历史图表。确认数据完整后再切换。

5. 准备好新旧机器的两个终端。在新机器安装同一条 Tunnel 的连接器（Cloudflare 面板 → 对应 Tunnel → 添加副本），启用后立即停用旧连接器。两边同时运行时，部分请求仍会转到已停止服务的旧机器。

   ```sh
   # 新机器，执行 Cloudflare 给出的安装命令后
   sudo systemctl enable --now cloudflared
   sudo systemctl is-active cloudflared
   ```

   ```sh
   # 旧机器
   sudo systemctl disable --now cloudflared
   ```

6. 删除操作电脑临时添加的 hosts 行，关闭临时代理和 SSH 转发。通过公网原域名重新登录，检查 Agent 上线情况。v1.8.4 之前的 Agent 如果在迁移期间遇到认证失败，需在恢复完成后到对应机器手动重启 Agent。按上文第 5、6 步处理本机 Agent、定时备份及清理。回退时先停新连接器和新 Server，再启动旧 Server 和旧连接器。
