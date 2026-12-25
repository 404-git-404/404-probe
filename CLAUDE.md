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

- 编译和代码测试（单测、竞态、随机故障、安装器夹具、前端）一律用 `bt` 在编译机上跑，不用本机的 WSL。编译机登记见不提交的 `CLAUDE.local.md`，用法见 `bt` 所在目录的 README。`bt` 只测已提交的内容：`bt run <任务名> <提交> quick|race [包]|fixtures|node [套件]|chaos <种子> <轮数> <会话数>`，`quick` 跑 `go vet`、`go build` 和全仓 `go test`。同一时间只跑一个任务。
- 本机施工时先用 `go version` 核对 `go.mod` 的 `toolchain`。Windows 可用 `./.tools/go/bin/go.exe` 引导，保持 `GOTOOLCHAIN` 默认。提交前做 `go vet` 和针对性测试。重复 20 次带 `-timeout=60m`。
- 在 Windows 上跑全仓测试要在沙箱外。R31 使用真实 Python 和 Git Bash，必要时设置 `R31_PYTHON` 和 `R31_BASH`。worktree 的 VCS 构建信息失败用独立干净克隆对照。发布的 Linux 测试需要 IPv6 回环可用，Go 临时路径要短，避免 Unix socket 触及路径上限。
- 全仓测试使用非 root。Linux root 安装器测试经 `scripts/installer-fixture.py`，要求金丝雀、宿主路径和服务快照、设备 mode/uid/gid/ctime 比对通过。禁止在真实安装主机上用 root 直接跑全仓测试。明确记录 PASS、SKIP 和首次失败，复测保留独立日志。
- 旧 Node 基线是改用编译机之前在本机环境记录的：`test-p1-agent-state.cjs`（24/51）、`test-p2c-google-ui.cjs`（3/2）、`test-n3-network-quality.cjs`（10/4）以及 `test-m02-real-chain.cjs` 的 R33 焦点检查（6/1）。只有核对为相同基线的失败才归入历史问题。编译机（Node 24）上 2026-12-23 按默认 `node` 阶段跑 `6451fb2bb`：`test-m02-real-chain.cjs` 和 `test-p1-agent-state.cjs` 通过，`test-p2c-google-ui.cjs` 仍是 2 个已知失败，`test-n3-network-quality.cjs` 不在默认选择里、没有跑。Go 偶发和 root 夹具历史见 v1.3.1 发布报告，先保留首次结果再针对性复测。
- 编译机上的布局差异：`test-v183-gm-s1-browser.cjs` 的 A/B/C 用例在 `rail rows fit without clipping` 断言失败，v1.8.5 的代码在该机上同样失败，不是回归。它没有记入 `release-node-known-failures.json`，所以 `node` 阶段退出码为 1，要人工核对失败的只有这一条。
- 已知偶发（v1.5.0 S2 评审登记）：`internal/server` 的 `TestPlanRenewalCleanupRealBatchesStartupTickerAndShutdown` 在本机 WSL2 Debian 的 `-race` 下偶发 `plan_renewal_retention_test.go:124: database is locked (5) (SQLITE_BUSY)`（约 4 秒处失败）。`-count=20` 单跑该用例：本版之前的基线 `c4e18b6e9` 和候选各有失败轮次，基线上也有，不是回归（续期相关文件自 v1.4.1 起没有改动）；Windows 的 `-race` 没见到，编译机上没有专门复现过。遇到时保留首次失败，单独重跑，不把重跑通过写成首次通过。这一版不修。
- 仓库文本一律 LF，Git 使用 `core.autocrlf=false`。提交用 `type(scope): subject`，作者邮箱为 `305518817+404-git-404@users.noreply.github.com`。同一版本指定一方负责数据库迁移。

## 发布

1. 各批次互审后，从 `main` 开出 `dev/v1.9.0`。合入已评审的前端、后端和文档改动后，执行快速档 A 段并推送开发分支。A 段通过后进入 C 段发布和真机验证。
2. 准备 UTF-8 LF 的发布说明，再用下列命令生成候选。输出路径使用仓库外的 ASCII 正斜杠路径。

   ```powershell
   python -B scripts/release.py prepare --version v1.9.0 --from-version v1.8.5 --upgrade-floor v1.8.4 --out D:/Claude-Github/release-records/v1.9.0/tmp-rel/prepare --notes D:/Claude-Github/release-records/v1.9.0/tmp-rel/RELEASE_NOTES_v1.9.0.md
   ```

   命令在独立克隆产生候选提交。快速档用 `bt` 在编译机上跑：`quick`、`fixtures`（动态安装器夹具，零跳过）、`release.py shell`，再用 `release.py build` 和 `verify` 生成和校验七件产物。新增或改动的前端测试沿用交叉评审结果或单独补测。A 段沿用改动包的竞态检查结果。
3. v1.9.0 支持从 v1.8.5 或 v1.8.4 升级，最低数据库 schema 为 56，当前 schema 为 57。A 段用带大量资源和网络质量历史的库演练两个升级起点，只运行二进制，记录用时、完整性、外键和行数，并强杀一次迁移确认能重来。C 段在测试机做主备演练和单机升级验证。单机日常升级先升 Server，再由面板升级 Agent；主备模式只能先升级备机，步骤见 [docs/ha.md](docs/ha.md)。升级窗口由安装器保证。R31 登记表在下版补入正式 tag 提交、schema 和表增删。
4. C 段将验收通过的候选合入 `main` 并推到 `release/v1.9.0`，注释 tag 指向候选提交。创建 release 时先用 `--latest=false`，附七件资产和 `SHA256SUMS` 自身摘要。下载回核对全部资产以及正文摘要，再执行测试机升级和验收。维护者确认后进入 D 段，把 v1.9.0 标为 latest 并整理 ROADMAP。推送传输中断先用 `git ls-remote` 核对状态，状态明确且未变时可原样重试。

Web 升级按精确 tag 解析目标版本。目标 release 必须是已发布的正式版本，草稿和预发布均不可用。测试 Server 必须运行该 release 对应的提交。

## 测试机与凭据

- 先读不提交的 `CLAUDE.local.md`，只操作已登记的测试机。不碰正式环境。仓库、日志、报告、聊天均不得含测试机别名、地址、连接信息、密钥、管理员密码或 token。只操作本项目及所需的测试工具，改防火墙、重启主机或可能丢失数据时停下来问。
- 测试 Server 全新装可选择安装器生成随机管理员密码，保存在测试 Server 的 root 专属 0600 文件 `/root/404-probe-test-web-password`。可在测试 Server 用 `404-probe-install web-password reset` 重新随机生成，重置会使旧密码失效。正式环境管理员密码和手动注册的永久 enrollment value 由维护者亲自在 TTY 输入。
- 测试 Agent 一键注册使用测试 Server 的 `404-probe-install oneclick-token` 生成一次性 43 字符 token。Server 和 Agent 只用 0600 文件存放，以 `PROBE_404_ENROLL_TOKEN_FILE` 交给安装器。安装成功或失败均清理两端文件。验证完关闭隧道，清理本轮临时目录并保留脱敏证据。
- 测试机助手的三个安装路径都使用本机候选产物。Agent 升级走候选 Server 的 Web 路径，需要同提交的 release 资产已可下载。助手用法和本机配置见 [scripts/release-tools.md](scripts/release-tools.md)。S0 只做语法检查与离线 dry-run。
