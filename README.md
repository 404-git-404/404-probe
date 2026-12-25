# 404-probe

自托管的 VPS 状态与网络质量监控面板。

## 安装 / 升级 Server

```bash
curl -fsSL https://github.com/404-git-404/404-probe/releases/latest/download/install.sh | sudo bash
```

## 网络慢时的升级办法

1. 从同一个官方 Release 下载 `install.sh`、`SHA256SUMS`、`RELEASE-METADATA.json` 和对应架构的 Server、Agent 二进制，放在同一目录。
2. 用 `sha256sum SHA256SUMS` 核对 Release 正文公布的摘要，再用 `sha256sum --check --strict --ignore-missing SHA256SUMS` 核对已下载的文件。确认所需文件都显示 `OK`。
3. 在该目录运行以下命令，把 `vX.Y.Z` 换成所下载的版本。

   ```bash
   sudo PROBE_404_VERSION=vX.Y.Z PROBE_404_LOCAL_ASSET_DIRECTORY="$PWD" bash ./install.sh
   ```

## 主备模式

两台自己的服务器一主一备，当班机坏了由备机接手，面板地址不变。开通、切换、升级和排错见 [docs/ha.md](docs/ha.md)。

## 许可

[MIT](LICENSE)
