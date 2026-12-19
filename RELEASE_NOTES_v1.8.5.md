# 404-probe v1.8.5

## 升级要求

- Server 支持从 v1.8.4 或 v1.8.3 升级。更早的版本请先用官方安装器升到 v1.8.3。请保留升级备份。升级窗口由安装器保证，手动替换二进制不保证。
- 先升级 Server，再升级 Agent。新旧版本混用时可以照常工作。Server 和 Agent 都升级到 v1.8.5 后才会减少两者之间的流量。

## v1.8.5 的变化

- Agent 和 Server 之间的流量明显减少。Agent 在上报时一并询问有无待办任务，上报内容会压缩，Server 只在设置变化时重发。任务、升级和删除下发后通常约 10 秒内被领取，以前空闲时最多约 30 秒。
- PVE 宿主机默认排除 `vmbr*`、`fwbr*`、`fwpr*`、`fwln*`、`vnet*`、`ifb*`，避免重复统计流量。升级后显示的宿主机流量变小属于正常现象。显式设置 `--network-include` 的配置继续生效。
- 未设置套餐的机器可以在「详情 → 管理 → 出口地区」手动选择或清除地区。
- 登录面板后可访问 `/api/v1/web/debug/traffic`，按接口查看自 Server 启动以来累计的流量。

## 从 v1.8.3 升级

中间版本的改动见 [v1.8.4 更新说明](https://github.com/404-git-404/404-probe/releases/tag/v1.8.4)。

## 慢网络升级步骤

1. 从 [v1.8.5 官方 Release](https://github.com/404-git-404/404-probe/releases/tag/v1.8.5) 下载 `install.sh`、`SHA256SUMS`、`RELEASE-METADATA.json` 及对应架构的 Server、Agent 二进制，放在同一目录。
2. 运行 `sha256sum SHA256SUMS`，与发布时公布的摘要核对。再运行 `sha256sum --check --strict --ignore-missing SHA256SUMS`，确认所需文件均显示 `OK`。
3. 在该目录运行以下命令。

   ```bash
   sudo PROBE_404_VERSION=v1.8.5 PROBE_404_LOCAL_ASSET_DIRECTORY="$PWD" bash ./install.sh
   ```
