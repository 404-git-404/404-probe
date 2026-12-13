# 404-probe 项目约定

Server、Agent 和发布元数据分别在 `cmd/server`、`cmd/agent`、`cmd/release-metadata`。Web 资源在 `web/static`，安装器为 `install.sh`。

## 分工与节奏

- v1.6.1 从完成文档精简的 `main` 开出 `dev/v1.6.1`，起点 schema 50，本版不加迁移，支持从 v1.6.0、v1.5.1 或 v1.5.0 升级。四项范围见 `release-records/v1.6.1/v161-计划.md`。
- Codex（gpt-6.2-sol，high）负责查清 `direct` 的来源。如果问题在 Agent 或 Server，则在 `codex/v161-s1` 修复并验收。Antigravity（AGY）负责每组一个输出插槽、画布滚动和平移、节点自由拖动。都只施工明确授权的任务。
- Codex 负责本版的评审、合并和发布，评审通过后合到 `dev/v1.6.1`。AGY 负责 B 段，独立评审 Codex 的改动。
- 同时最多两个会话，通常一个施工和一个评审或测试。评审方可评审上一批，施工方可施工下一批。
- 任务书写目标、范围和验收标准。自己的脚本或环境故障自行修复重跑。需要改变产品方向、触及正式环境或可能丢失数据时停下来问。
- 评审只查实际问题。阻塞项附复现步骤或失败测试，最多一轮复审，剩余记录为遗留。补充说明、反向验证及变异测试仅在安全相关改动确有需要时做。
- 报告写结论、改动、测试和遗留，记录本轮联网操作及临时环境变量名称和用途。会话和报告命名示例为 `v161-CX-1`，报告存于 `D:/Claude-Github/release-records/v1.6.1/`。对维护者的回复最多五行，包含结论、需要其处理的事项及报告路径。

## 日常验证

- 施工和评审先用 `go version` 核对 `go.mod` 的 `toolchain`。Windows 可用 `./.tools/go/bin/go.exe` 引导，保持 `GOTOOLCHAIN` 默认。运行 `go vet ./...`、`go test ./... -count=1` 和相关 Node 测试。重复 20 次带 `-timeout=60m`。
- Windows 全仓测试在沙箱外跑。R31 使用真实 Python 和 Git Bash，必要时设置 `R31_PYTHON` 和 `R31_BASH`。worktree 的 VCS 构建信息失败用独立干净克隆对照。发布的 Linux 测试需要 IPv6 回环可用，Go 临时路径要短，避免 Unix socket 触及路径上限。
- 全仓测试使用非 root。Linux root 安装器测试经 `scripts/installer-fixture.py`，要求金丝雀、宿主路径和服务快照、设备 mode/uid/gid/ctime 比对通过。禁止在真实安装主机上用 root 直接跑全仓测试。明确记录 PASS、SKIP 和首次失败，复测保留独立日志。
- 旧 Node 基线为 `test-p1-agent-state.cjs`（24/51）、`test-p2c-google-ui.cjs`（3/2）、`test-n3-network-quality.cjs`（10/4）以及 `test-m02-real-chain.cjs` 的 R33 焦点检查（6/1）。只有核对为相同基线的失败才归入历史问题。Go 偶发和 root 夹具历史见 v1.3.1 发布报告，先保留首次结果再针对性复测。
- 已知偶发（v1.5.0 S2 评审登记）：`internal/server` 的 `TestPlanRenewalCleanupRealBatchesStartupTickerAndShutdown` 在 WSL2 Debian 的 `-race` 下偶发 `plan_renewal_retention_test.go:124: database is locked (5) (SQLITE_BUSY)`（约 4 秒处失败）。`-count=20` 单跑该用例：本版之前的基线 `c4e18b6e9` 和候选各有失败轮次，基线上也有，不是回归（续期相关文件自 v1.4.1 起没有改动）；Windows 的 `-race` 没见到。遇到时保留首次失败，单独重跑，不把重跑通过写成首次通过。这一版不修。
- 仓库文本一律 LF，Git 使用 `core.autocrlf=false`。提交用 `type(scope): subject`，作者邮箱为 `305518817+404-git-404@users.noreply.github.com`。同一版本指定一方负责数据库迁移。

## 发布

1. 各批次互审后，从 `main` 开出 `dev/v1.8.3` 准备候选（v1.8.3 的后端、安装器和文档批次在 A 段第一步评审后合入开发分支）。严格档在 A 段运行一次完整发布检查并推送开发分支。前端的 B 段独立评审已完成，A 段通过后进入 C 段发布和真机验证。
2. 执行一条准备和验收命令，路径替换成实际仓库外的 ASCII 正斜杠路径。发布说明先准备好 UTF-8 LF 文件。
   ```powershell
   python -B scripts/release.py all --version v1.8.3 --from-version v1.8.2 --upgrade-floor v1.8.1 --out D:/Claude-Github/release-records/v1.8.3/tmp-rel/windows --notes D:/Claude-Github/release-records/v1.8.3/tmp-rel/RELEASE_NOTES_v1.8.3.md
   ```
   命令在独立克隆产生候选提交、七件产物和 `results.md`。按发布任务书在 Windows 和 WSL2 Debian 验证同一提交，两个平台都跑全仓 Go 和全仓 `-race`。动态安装器夹具在 Debian 运行，要求零跳过。报告失败时按其提示单步重跑。
3. v1.8.3 支持从 v1.8.1 或 v1.8.2 升级，最低数据库 schema 为 53，当前 schema 为 55（本版不改 schema）。C 段真机分别执行 v1.8.2 → v1.8.3 和 v1.8.1 → v1.8.3 升级，先升 Server，再由面板升级测试 Agent，并完成本版真机验证（详情三个页面的新布局、左侧分组下拉、重启不受冷却限制、恢复后登录页提示、卸载无残留、城市中文搜索、换皮肤立即生效、服务采集及其余修复项）与迁移文档演练。数据库审计脚本先显式关闭 SQLite 连接。升级窗口由安装器保证，发布说明写明支持起点和手动替换二进制的限制。R31 登记表在下版补入正式 tag 提交、schema 和表增删（v1.8.3 无表增删）。
4. 将验收通过的候选合入 `main` 并推到 `release/v1.8.3`，注释 tag 指向候选提交。创建 release 时先用 `--latest=false`，附七件资产和 `SHA256SUMS` 自身摘要。下载回核对全部资产以及正文摘要，再执行测试机升级和验收。维护者确认后进入 D 段，把 v1.8.3 标为 latest（v1.8.2 保持不标）并整理 ROADMAP。推送传输中断先用 `git ls-remote` 核对状态，状态明确且未变时可原样重试。

Web 升级按精确 tag 解析目标版本。目标 release 必须是已发布的正式版本，草稿和预发布均不可用。测试 Server 必须运行该 release 对应的提交。

## 测试机与凭据

- 先读不提交的 `CLAUDE.local.md`，只操作已登记的测试机。不碰正式环境。仓库、日志、报告、聊天均不得含测试机别名、地址、连接信息、密钥、管理员密码或 token。只操作本项目及所需的测试工具，改防火墙、重启主机或可能丢失数据时停下来问。
- 测试 Server 全新装可选择安装器生成随机管理员密码，保存在测试 Server 的 root 专属 0600 文件 `/root/404-probe-test-web-password`。可在测试 Server 用 `404-probe-install web-password reset` 重新随机生成，重置会使旧密码失效。正式环境管理员密码和手动注册的永久 enrollment value 由维护者亲自在 TTY 输入。
- 测试 Agent 一键注册使用测试 Server 的 `404-probe-install oneclick-token` 生成一次性 43 字符 token。Server 和 Agent 只用 0600 文件存放，以 `PROBE_404_ENROLL_TOKEN_FILE` 交给安装器。安装成功或失败均清理两端文件。验证完关闭隧道，清理本轮临时目录并保留脱敏证据。
- 测试机助手的三个安装路径都使用本机候选产物。Agent 升级走候选 Server 的 Web 路径，需要同提交的 release 资产已可下载。助手用法和本机配置见 [scripts/release-tools.md](scripts/release-tools.md)。S0 只做语法检查与离线 dry-run。
