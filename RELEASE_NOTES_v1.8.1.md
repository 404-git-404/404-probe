# 404-probe v1.8.1

## 升级要求

- **Server 支持从 v1.8.0 或 v1.7.0 升级。** 更早的版本请先用对应的官方安装器升到 v1.7.0。
- 先升级 Server，再升级 Agent。
- 从 v1.7.0 直接升级的，v1.8.0 带来的新功能见 [v1.8.0 发布说明](https://github.com/404-git-404/404-probe/releases/tag/v1.8.0)。
- 「立即重启」需要 Agent 也升到 v1.8.1。
- 安装器会将数据库 schema 迁移到 53。请保留升级前的受保护备份。升级窗口由安装器保证，手动替换二进制不保证。

## 新增：系统更新后立即重启

- 从面板执行系统更新以后，如果机器需要重启，「详情 → 系统 → 系统更新」里会出现「立即重启」，输入设备名确认后执行。
- 只有这种情况能从面板重启机器，一次系统更新只能对应一次重启。
- 开关「允许面板安装系统更新」改名为「允许面板安装系统更新和重启」。
- 重启超过 10 分钟没有连回来，设备会显示「重启后未恢复连接」并进入「需要关注」。

## 修复

- 卸载 Agent 时没有删除盘型测试文件 `/.404-probe-disktype`。重新安装 v1.8.1 Agent 时会顺带清掉 v1.8.0 卸载留下的文件。
- 卸载 root 采集时留下 `/var/lib/404-probe-root-collector` 目录。
- 磁盘卡住时重启机器，「磁盘卡住」告警一直不结束。
- `404-probe-install database restore-backup` 在 Server 不监听 8080 时误判恢复失败。
- 硬件页「已挂载合计」把同一个分区的多个挂载点重复计算。

## 文档

- [docs/server-migration.md](docs/server-migration.md) 补充了目标机器已经装有 Agent 时的做法。

## 慢网络升级步骤

1. 从 [v1.8.1 官方 Release](https://github.com/404-git-404/404-probe/releases/tag/v1.8.1) 下载 `install.sh`、`SHA256SUMS`、`RELEASE-METADATA.json` 和对应架构的 Server、Agent 二进制，放在同一目录。
2. 用 `sha256sum SHA256SUMS` 核对 Release 正文公布的摘要，再用 `sha256sum --check --strict --ignore-missing SHA256SUMS` 核对已下载的文件。确认所需文件都显示 `OK`。
3. 在该目录运行以下命令：

   ```bash
   sudo PROBE_404_VERSION=v1.8.1 PROBE_404_LOCAL_ASSET_DIRECTORY="$PWD" bash ./install.sh
   ```
