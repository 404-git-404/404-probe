# 404-probe v1.8.4

## 升级要求

- **Server 支持从 v1.8.3 或 v1.8.2 升级。** 更早的版本请先用官方安装器升到 v1.8.2。
- 先升级 Server，再升级 Agent。认证失败后自动重试和磁盘总量修正需要将 Agent 也升到 v1.8.4。
- 安装器会将数据库 schema 从 55 迁移到 56。请保留升级前的受保护备份。升级窗口由安装器保证，手动替换二进制不保证。

## v1.8.4 的变化

- Agent 连接 Server 时遇到普通认证失败会自动重试，后续约每 10 分钟一次。认证恢复后会自动上线，无需逐台重启。
- 从 R2 恢复成功后，登录页会提示「恢复完成，请用备份时的密码登录」，避免误报恢复失败。
- 性能实测的雷达图每项采用 0～100 刻度，外圈代表当前顶级水平，积分和性能分保持原有算法。
- 在 LXC 等容器中，处理器只显示线程数，磁盘只显示容器内挂载的卷，并注明显示的是存储池容量。
- 磁盘总量避免重复计入 loop 设备上的文件系统，例如 Incus 的镜像文件存储池。
- 同一目标的相邻网络告警间隔不超过 5 分钟时，会合成一条记录，例如先全部失败，随后出现丢包。
- 从网络状态等页面点击左侧「全部分组」等筛选项时，会正确返回设备页并选中该项。
- 简化了 Server 迁移步骤。[Server 迁移文档](https://github.com/404-git-404/404-probe/blob/v1.8.4/docs/server-migration.md)

## 从 v1.8.2 升级

中间版本的改动见 [v1.8.3 更新说明](https://github.com/404-git-404/404-probe/releases/tag/v1.8.3)。

## 慢网络升级步骤

1. 从 [v1.8.4 官方 Release](https://github.com/404-git-404/404-probe/releases/tag/v1.8.4) 下载 `install.sh`、`SHA256SUMS`、`RELEASE-METADATA.json` 和对应架构的 Server、Agent 二进制，放在同一目录。
2. 用 `sha256sum SHA256SUMS` 核对发布时公布的摘要，再用 `sha256sum --check --strict --ignore-missing SHA256SUMS` 核对已下载的文件。确认所需文件都显示 `OK`。
3. 在该目录运行以下命令。

   ```bash
   sudo PROBE_404_VERSION=v1.8.4 PROBE_404_LOCAL_ASSET_DIRECTORY="$PWD" bash ./install.sh
   ```
