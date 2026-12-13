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

通过 Cloudflare Tunnel 暴露面板时，边缘证书由 Cloudflare 管理，不需要修改 DNS，也不需要在新旧机器上放置 TLS 证书。

> **注意**：新旧两台机器上的 `cloudflared` **不能同时启用**，否则 Cloudflare 会将同一条 Tunnel 的流量分流到两台机器。

1. 在旧机器上同时停止 404-probe Server 和 `cloudflared`（可同时禁用自启，防止重启后与新机器抢流）：

   ```sh
   sudo systemctl stop 404-probe-server.service
   sudo systemctl disable --now cloudflared
   ```

2. 在旧机器上立即上传最后一份备份，并记下输出中的完整 R2 对象名和字节数：

   ```sh
   sudo 404-probe-install backup-now
   ```

3. 在新机器上按上文第 3 步安装同版本（或支持该备份 schema）的 404-probe Server，监听地址和端口与旧机器一致（与 Tunnel 的 Service URL 相同）。此时原域名还不能访问新面板。请选择一种恢复方式。

   - **命令行恢复**（推荐）。先按上文的命令从 R2 恢复备份，确认新 Server 正常启动，再执行第 4 步。
   - **面板恢复**。确认旧机器的连接器已停用，先执行第 4 步，再用原面板域名登录新 Server，按上文的面板步骤恢复，完成后继续第 5 步。

4. 在新机器上安装同一条 Tunnel 的连接器（在 Cloudflare 面板进入对应 Tunnel → 添加副本获取安装命令），并启用运行：

   ```sh
   sudo systemctl enable --now cloudflared
   ```

5. 通过原面板域名登录，确认所有 Agent 都重新连上、历史图表与配置完整、「Server」徽章已跟到新机器（新机器需要监控本机时按上文第 5 步运行 `sudo 404-probe-install setup-local-agent`）。
6. 确认一切正常后，卸载旧机器上的 `cloudflared`（如保留旧机器作为回退观察，在彻底退役前务必保持旧机器的 `cloudflared` 处于停用且禁用状态），并清理两端临时凭据文件和新机器上的 `/var/lib/404-probe-backup-recovery/`（见上文第 6 步）。
