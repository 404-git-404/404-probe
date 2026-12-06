# 迁移 404-probe Server

1. 在旧 Server 的面板「设置 → 异地备份」保存 R2 连接信息和 age 公钥，确认私钥可用。准备能在新机器上使用的面板域名、TLS 证书和反向代理配置。两台机器应有不同的 `/etc/machine-id`。
2. 停止旧 Server，随即上传最后一份备份。记下命令输出中的完整 R2 对象名和字节数。

   ```sh
   sudo systemctl stop 404-probe-server.service
   sudo 404-probe-install backup-now
   ```

   OpenRC 使用 `sudo rc-service 404-probe-server stop`。如命令提示未配置 R2，启动旧 Server 完成面板配置，再重新停止并备份。
3. 在新机器安装同版本或支持该备份 schema 的 404-probe Server。保持原面板域名作为公开地址，配置证书和反向代理。将 age 私钥及 R2 配置 JSON 存为仅 root 可读的 0600 文件。JSON 包含 `endpoint`、`bucket`、`access_key_id`、`secret_access_key` 四项。

   ```sh
   sudo 404-probe-install database restore-backup \
     --key /secure/backup.agekey \
     --from-r2 '完整的 R2 对象名，包括前缀' \
     --r2-config /secure/r2.json
   ```

   恢复助手验证 SQLite 完整性并要求输入 `RESTORE`。它保全新机器覆盖前的数据库和配置，恢复完成后启动 Server，并暂停定时备份。恢复本地文件时使用 `--file /secure/backup.tar.zst.age`。详见 [异地备份与恢复](r2-backup.md)。
4. 用域名解析覆盖或测试请求验证新 Server 的 HTTPS 和面板登录，再把原域名的 DNS 指向新机器。待 Agent 重新连上后，核对设备数量、组和标签、网络目标、套餐、事件及历史图表。
5. 如果新机器已有 Agent，等它上报后检查「Server」徽章和删除保护是否随之移到新机器。新机器需要安装本机 Agent 时，在恢复后执行 `sudo 404-probe-install setup-local-agent`，再核对该徽章。确认 R2 连接和下一次定时备份，根据需要在面板重新启用备份。
6. 验收前保留旧 Server 的数据和最后一个备份对象。需要回退时先停新 Server，再将 DNS 指回旧机器并启动旧 Server。若新 Server 已写入需要保留的记录，先备份新 Server，再决定如何恢复。验收完成后再退役旧机器并清理两端临时凭据文件。
