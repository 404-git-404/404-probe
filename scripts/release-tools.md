# 发布与测试机工具

## 发布准备

在干净的开发分支上用 Python 3.11+、Git、Bash、支持 --test-force-exit 的 Node 及 go.mod 指定的 Go 运行。Windows 使用 Git Bash。输出路径用仓库外的 ASCII 正斜杠绝对路径，无空格。

```powershell
python -B scripts/release.py prepare --version v2.0.0 --from-version v1.9.0 --upgrade-floor v1.8.5 --out D:/Claude-Github/release-records/v2.0.0/tmp-rel/prepare --notes D:/Claude-Github/release-records/v2.0.0/tmp-rel/RELEASE_NOTES_v2.0.0.md
```

- 在 `--out/candidate` 建立独立克隆和提交。原分支保持干净。发布说明标题为 `# 404-probe v2.0.0`，包含“支持从 v1.9.0 或 v1.8.5 升级”和“手动替换二进制不保证”。候选预演可以省略 `--notes`，脚本会为版本和升级窗口生成简短说明。
- `--from-version` 指定上一版，`--upgrade-floor` 指定最低升级版本，默认与上一版相同。升级起点从 R31 注册表读取，校对本地 tag 和 schema。v2.0.0 的升级起点为 v1.9.0 和 v1.8.5，起点 schema 分别为 57 和 56，目标 schema 为 57。
- 仓库根目录只保留最近两版更新说明：`prepare` 在候选提交里留下目标版本和上一版（`--from-version`）的 `RELEASE_NOTES_*.md`，删掉更旧的。旧版说明在各自的 tag 和 GitHub Release 里，release 正文链接说明文件时指向 tag，不指向 `main`。
- `build` 调用现有构建脚本。`verify` 校对七个文件、LF、SHA-256、ELF 的 Go 版本和 Git 构建信息。可用 `python -B scripts/release.py verify --out <原输出目录>` 单步重跑。构建重跑把上一批文件保存在相邻目录。
- `go` 运行全仓 vet 和测试，`race` 用上个 tag 到候选提交的 Go 文件选包。v2.0.0 快速档用 `bt` 在编译机上跑（机器登记见不提交的 `CLAUDE.local.md`，用法见 `bt` 所在目录的 README），固定 Go 1.26.8：`quick` 运行全仓 vet、构建和非竞态单测，`fixtures` 执行动态安装器夹具（要求零跳过），`shell` 阶段用脚本任务运行。全仓单测用 `quick`，不要在脚本任务里跑 `release.py go`：脚本任务的临时目录在硬盘上，`internal/ha` 的双进程故障测试会假失败。竞态检查沿用施工与评审结果。`node` 沿脚本引用选取相关套件。`results.md` 列出最近一次 Node 的套件和用例结果。`release-node-known-failures.json` 按套件和用例名称记录历史失败。`KNOWN FAIL` 不阻塞，`XPASS` 提示已知用例变为通过，`FAIL` 阻塞发布。
- 为 Linux 运行器创建具备 `sudo` 权限的非 root 用户，用该用户运行发布命令，并启用 IPv6 回环。动态安装器步骤还需要 `bubblewrap`、`strace`、Python 和无 404-probe 安装的 Linux 测试运行器。安装器步骤在编译机上约 46 分钟，2 核机器上约 1 小时，中途长时间没有输出是正常的。Windows 原生执行会将 Linux 动态夹具标为跳过。在编译机上用 `bt run <任务名> <提交> fixtures` 执行，不用本机的 WSL。
- Node 阶段查找本机 Chromium、Chrome 或 Edge，复用已安装的 Playwright，或用 npm 安装固定版本的 Playwright Core 到临时目录。可用 `M02_CHROMIUM` 和 `M02_PLAYWRIGHT` 指定本机工具。阶段为 M02、V109、V110 和 R45 构建候选的本机 Server，配置各套件的临时数据库和环境变量。缺少工具或准备失败时，受影响套件标为 `SKIPPED` 并列明原因。发布用的 Node 结果在编译机上取（`bt run <任务名> <提交> node`），该机上的已知布局差异见 `CLAUDE.md`。
- 准备命令只操作本地。发布时从干净候选克隆取准确提交，按 CLAUDE.md 推送、建 tag 和 release。

## 测试机

仅在维护者登记的测试主机执行。把别名、Agent 名称和连接参数设在本机不提交的环境或配置里。用 SSH config 别名及已核对的 host key，确保它们只指向测试机。Debian 测试机使用可非交互登录的 root SSH 别名，需提供 Python 3.11+。以下变量的值均留在本机。

| 本地环境变量 | 用途 |
|---|---|
| `PROBE_404_TEST_SERVER_SSH` | 测试 Server 的 SSH 别名 |
| `PROBE_404_TEST_AGENT_SSH` | 测试 Agent 的 SSH 别名 |
| `PROBE_404_TEST_AGENT_ORIGIN` | 由 Agent 访问测试 Server 的 HTTPS 或 HTTP 回环 origin |
| `PROBE_404_TEST_AGENT_NAME` | 新装 Agent 的注册名，供一次性 token 绑定 |

先离线演练。去掉 `--dry-run` 才会连接测试机。

```powershell
python -B scripts/test-machine-release.py server fresh --assets D:/Claude-Github/release-records/v2.0.0/tmp-rel/assets --dry-run
python -B scripts/test-machine-release.py server upgrade --from-version v1.9.0 --assets D:/Claude-Github/release-records/v2.0.0/tmp-rel/assets --dry-run
python -B scripts/test-machine-release.py agent fresh --assets D:/Claude-Github/release-records/v2.0.0/tmp-rel/assets --dry-run
python -B scripts/test-machine-release.py agent upgrade --from-version v1.8.5 --assets D:/Claude-Github/release-records/v2.0.0/tmp-rel/assets --dry-run
```

Server 新装使用默认回环地址及安装器随机密码。助手用 `PROBE_404_INSTALL_LOCAL_AGENT=y` 接受候选安装器的本机 Agent 默认选项，v1.3.1 会忽略该变量。脚本把密码写入测试 Server 的 `/root/404-probe-test-web-password`（root、0600），终端不显示。新装遇到现有安装或密码文件会停止。Server 升级检查起点，保留原有凭据和安装器的受保护备份，不自动轮换已有的上一份备份。Agent 新装由测试 Server 生成一次性 token，上传到目标的 0600 临时文件，成功或失败均清理两端。

Agent 升级使用测试 Server 正规 Web 路径，要求其已在运行精确候选提交、已有根专属随机密码文件，且同提交 release 资产可下载。助手按测试 Agent 的本机 ID 发起升级并核对最终版本、提交、二进制 SHA-256 和服务状态。评审时另用 `scripts/agent-state-snapshot.py` 做 R05 前后对照。测试机 SSH 隧道由本地维护，用完关闭。

在具备可用 IPv6 地址的测试 Agent 上检查网络质量 IPv6 通道可用，Server 收到的 `quality_capability.ipv6_address` 为 `present`。只有 IPv4 的测试 Agent 连续成功扫描至少五分钟后应报告 `none`。
