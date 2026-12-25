# 404-probe v1.9.0

## 升级要求

- Server 支持从 v1.8.5 或 v1.8.4 升级。更早的版本请先用官方安装器升到 v1.8.4。请保留升级备份。升级窗口由安装器保证，手动替换二进制不保证。
- 数据库结构有变化，Server 升级后第一次启动时自动迁移。升级成功后不能直接把程序换回 v1.8.5 或更早版本。
- 先升级 Server，再升级 Agent。新旧版本混用时可以照常工作。断线补传和部分系统更新修正要 Agent 也升级到 v1.9.0 才生效。
- 开通主备模式后，以后升级只能先升级备机。

## v1.9.0 的变化

### 主备容灾（默认不开）

用两台自己的服务器做一套主备：一台「当班机」提供面板，另一台「备机」实时保存同一份数据。当班机坏了，让备机接手，面板地址不变，Agent 不用重装。两台靠一个 Cloudflare R2 桶决定谁当班，数据经 R2 加密传给备机。不开通时，Server 的用法和以前一样。

开通步骤（两台都用 v1.9.0）：

1. 在现在的 Server 上运行 `sudo 404-probe-install ha init`，按提示填 R2 信息，记下显示的加入码。
2. 在没装过单机 Server、已装好 `cloudflared` 程序的备机上运行：

   ```bash
   curl -fsSL https://github.com/404-git-404/404-probe/releases/download/v1.9.0/install.sh | sudo PROBE_404_VERSION=v1.9.0 bash -s -- ha join
   ```

3. 粘贴加入码，等备机追平数据。面板「设置 → 主备」和 `sudo 404-probe-install ha status` 显示状态。

限制：

- 只支持两台使用 systemd 的 Debian。面板要经 Cloudflare Tunnel 用 `https://` 访问。
- 自动切换默认关，当班机坏了要在备机上手动接手。打开后备机约 5 分钟后自动接手；同时当班机超过 4 分钟连不上 R2 会自己停掉面板。
- 计划内切换不丢数据。自动切换和强制接手可能丢掉还没同步的最后一段。不会自动切回。
- 开着主备时，恢复备份和卸载要先退出主备。
- 同步持续占用两台的流量，另外每 12 小时完整传一次数据库。
- 加入码等于全部数据的钥匙，只粘贴到备机。不要克隆或从快照还原开着主备的机器。

开通前请先读 [主备模式说明](https://github.com/404-git-404/404-probe/blob/v1.9.0/docs/ha.md)。

### Agent 断线补传

Agent 连不上 Server 时会先在内存里保存数据，恢复后补传，资源图表最多补回最近约 1 小时。补传只填图表的空缺，离线事件、在线率和告警照原样记录。用来补资源图表的数据只存在内存里，Agent 在断线期间重启就补不回来。

### 系统更新的修正

- 机器需要重启时就能从面板重启，不再要求先用面板安装过更新。仍需打开「允许面板更新」，Server 本机仍不能从面板重启。
- 磁盘故障标记会在磁盘恢复后自动清除。
- 重启后「待更新」数量不再退回旧值。
- 「上次结果」能识别手动和自动安装的更新。
- 过时的失败记录显示为灰色。
- PVE 宿主机的重启确认框提示恢复时间会比普通机器长。

### 网页打开更快

带版本指纹的网页文件现在允许 Cloudflare 缓存，首次打开面板更快。这些是公开仓库里的静态文件，不含监控数据；页面和接口不缓存。

## 从 v1.8.4 升级

中间版本的改动见 [v1.8.5 更新说明](https://github.com/404-git-404/404-probe/releases/tag/v1.8.5)。

## 慢网络升级步骤

1. 从 [v1.9.0 官方 Release](https://github.com/404-git-404/404-probe/releases/tag/v1.9.0) 下载 `install.sh`、`SHA256SUMS`、`RELEASE-METADATA.json` 及对应架构的 Server、Agent 二进制，放在同一目录。
2. 运行 `sha256sum SHA256SUMS`，与发布时公布的摘要核对。再运行 `sha256sum --check --strict --ignore-missing SHA256SUMS`，确认所需文件均显示 `OK`。
3. 在该目录运行以下命令。

   ```bash
   sudo PROBE_404_VERSION=v1.9.0 PROBE_404_LOCAL_ASSET_DIRECTORY="$PWD" bash ./install.sh
   ```
