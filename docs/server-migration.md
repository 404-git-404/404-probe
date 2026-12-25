# 迁移 404-probe Server

开着[主备模式](ha.md)时不要用下面的迁移步骤：用备机接手，或先运行 `404-probe-install ha leave` 变回单机再迁移。

1. 在新机器安装同版本或支持备份 schema 的 Server。Web 公开地址填**原面板完整 HTTPS 地址**。核对 Tunnel 的 Service URL 和新 Server 实际监听的地址与端口。

   ```sh
   sudo systemctl cat 404-probe-server.service
   sudo ss -ltnp
   ```

   地址或端口不一致时，运行 `sudo systemctl edit --full 404-probe-server.service`。在单元文件的 `[Service]` 段修改 `ExecStart=` 中的 `--listen` 参数，其余参数保持原值。保存后执行以下命令，并用最后一条命令再次核对监听地址和端口。

   ```sh
   sudo systemctl daemon-reload
   sudo systemctl restart 404-probe-server.service
   sudo ss -ltnp
   ```
2. 在旧面板打开「设置 → 备份」，保存 R2 连接信息和 age 公钥，启用备份并点「立即备份」。等备份成功，记下最新对象名，准备对应的 age 私钥，再到旧机器停止 Server。

   ```sh
   sudo systemctl stop 404-probe-server.service
   ```

3. 先在旧机器停止并停用连接器。

   ```sh
   sudo systemctl disable --now cloudflared.service
   sudo systemctl show --property=ActiveState --value cloudflared.service
   ```

   确认第二条命令输出 `inactive` 后，再在新机器安装同一条 Cloudflare Tunnel 的连接器（Cloudflare 面板 → 对应 Tunnel → 添加副本）。在新机器启用并启动连接器，确认状态为 `active`。

   ```sh
   sudo systemctl enable --now cloudflared.service
   sudo systemctl is-active cloudflared.service
   ```

4. 打开原面板地址，用新装 Server 的密码登录。进入「设置 → 备份」，保存原 R2 连接信息和对象前缀。在「恢复」中点「列出备份」，选择第 2 步的对象，粘贴 age 私钥并确认恢复。
5. 等面板回到登录页，用**备份时的密码**登录，核对设备、分组、网络目标和历史图表。
6. v1.8.4 及以后的 Agent 通常在 10 分钟内自动重新连上。更早的版本在恢复完成后逐台 SSH 登录并重启 Agent。

   ```sh
   sudo systemctl restart 404-probe-agent.service
   ```

   OpenRC 上执行 `sudo rc-service 404-probe-agent restart`。

也可以用 `sudo 404-probe-install database restore-backup` 从本地文件或 R2 恢复，参数见[异地备份与恢复](r2-backup.md)。
