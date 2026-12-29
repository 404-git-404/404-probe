# 主备模式

两台自己的服务器，一台「当班机」提供面板，另一台「备机」实时保存同一份数据。当班机坏了，让备机接手，面板地址不变，Agent 不用重装。

两台靠 Cloudflare R2 上的一个「租约」决定谁当班，数据也经 R2 加密传给备机。任何时候只应该有一台在提供服务。

## 开通前准备

**当班机**（现在装着单机 Server 的那台）

- Debian，使用 systemd。其他系统不支持主备。
- 面板的公网地址是 `https://`，经 Cloudflare Tunnel 访问。`cloudflared.service` 和 Server 装在同一台机器上（Docker 里的连接器不支持）。
- 磁盘剩余空间至少是数据库的 2 倍再加 3 GiB。

**备机**

- Debian，使用 systemd，**没有装过单机 Server**。不要先装 Server。装过普通 Agent 没关系，会保留它的身份和历史。
- 装好 cloudflared **程序**，不要运行 `cloudflared service install`：

  ```sh
  sudo mkdir -p --mode=0755 /usr/share/keyrings
  curl -fsSL https://pkg.cloudflare.com/cloudflare-main.gpg | sudo tee /usr/share/keyrings/cloudflare-main.gpg >/dev/null
  echo "deb [signed-by=/usr/share/keyrings/cloudflare-main.gpg] https://pkg.cloudflare.com/cloudflared any main" | sudo tee /etc/apt/sources.list.d/cloudflared.list
  sudo apt-get update && sudo apt-get install cloudflared
  ```

  如果当班机的连接器不是用 token 配置的（而是配置文件），备机要先自己按同一个 Tunnel 建好 `cloudflared.service`，再停掉它。
- 时钟准确（误差小于 60 秒），能访问 R2 和面板公网地址。
- 磁盘剩余空间至少是数据量的 3 倍再加 3 GiB。

**R2**

1. Cloudflare 面板 → R2 → 创建一个存储桶。可以和每日备份用同一个桶，但前缀不能重叠。
2. R2 → 管理 API 令牌 → 创建令牌，权限选「对象读和写」，只指定这个桶。**有效期（TTL）选永久**：令牌到期后两台都读不到租约，开着自动切换时面板会停。
3. 记下账户 ID、Access Key ID、Secret Access Key（后两个只显示一次）。

两台的程序版本必须完全一样。

## 开通

在当班机上：

```sh
sudo 404-probe-install ha init
```

按提示给机器起名、输入 R2 信息（密钥不回显）。也可以用 `--r2-file /root/r2.txt`，文件权限必须是 0600，内容为：

```text
account_id=账户ID
bucket=桶名
access_key=Access Key ID
secret_key=Secret Access Key
prefix=404-probe-ha
```

确认后面板和 Agent 上报会停几十秒，然后这台进入主备模式，并等第一份完整数据传到 R2。最后显示一段**加入码**。

加入码里有 R2 密钥、数据解密私钥和 Tunnel token，拿到它等于拿到全部数据。只粘贴到备机，不要发到聊天或存进文件。需要再看一次：

```sh
sudo 404-probe-install ha join-code
```

中途失败会自动恢复成原来的单机。中途断电，重新运行 `ha init` 会接着做或先恢复原状。

## 加入备机

在备机上（`vX.Y.Z` 换成当班机的版本）：

```sh
curl -fsSL https://github.com/404-git-404/404-probe/releases/download/vX.Y.Z/install.sh | sudo PROBE_404_VERSION=vX.Y.Z bash -s -- ha join
```

粘贴加入码（不回显），起一个和当班机不同的名字，等它追平数据。面板「设置 → 主备」里能看到备机后，就加入好了。

两台上的本机 Agent 会改为连面板的公网地址，这样谁当班都收得到。备机上原来的普通 Agent 会转成本机 Agent；原来没装 Agent 的，最后可以粘贴面板「添加 Agent」生成的一次性令牌来接入，回车跳过，以后运行 `sudo 404-probe-install setup-local-agent` 补装。

中途失败会撤掉这次装的东西，当班机不受影响。

## 日常查看

```sh
sudo 404-probe-install ha status
```

两台都能运行。显示本机是当班机还是备机、备机落后多少秒、自动切换开没开、最近几次切换。面板「设置 → 主备」有同样的信息。

## 手动切换和切回

切换前先等批量升级、批量更新和备份跑完，没跑完的会中断，切换后要重新点一次。

在**要接手的那台**上：

```sh
sudo 404-probe-install ha takeover
```

当班机在线时，这是计划内切换：它先把数据交完，再停下，数据不丢。换班那十几秒里正在保存的修改如果没有确认成功，切换完刷新看一下，没有就再改一次。命令会一直等到公网地址由新机器应答，最后显示「切换完成，中断 N 秒」。想切回来，到另一台运行同一条命令。

当班机最近 90 秒没有续约（关机、断网、坏了）时，普通的 `takeover` 会拒绝，要用：

```sh
sudo 404-probe-install ha takeover --force
```

`--force` 只在自动切换关着时使用（开着时备机会自己接手；要强制就先在当班机上关掉它）。唯一的例外是下面说的「备机数据落后，没有自动接管」。它要观察两分钟确认当班机没有动静，公网地址仍能访问时拒绝。运行前**先确认旧当班机已经关机或停掉了 cloudflared**，否则可能两台同时运行。备机落后的那一段数据会丢。命令会先告诉你大约会丢多久的改动和记录、副本数据截至多久以前，输入 `yes` 才继续。丢失时间按旧当班机最后一次续约计算；它只是连不上 R2 而仍在运行时，副本时间之后写下的内容也会丢。

## 自动切换

```sh
sudo 404-probe-install ha auto on
sudo 404-probe-install ha auto off
```

在当班机上运行。默认是关。面板「设置 → 主备」也能开关。

| | 关（默认） | 开 |
| --- | --- | --- |
| 当班机坏了 | 面板停着，等你在备机上 `takeover --force` | 约 5 分钟后备机自动接手 |
| 当班机连不上 R2 | 面板照常运行，数据暂时不同步给备机 | **超过 4 分钟，当班机自己停掉面板**，避免和接手的备机同时运行 |
| 数据 | 切换时机由你决定 | 可能丢掉还没同步的最后一段 |

所以开着自动切换时，R2 故障超过 4 分钟面板会先停。没有备机时自动切换会自己关闭。

R2 整体故障恢复后，备机会再观察一分钟，健康的当班机继续当班。

备机的数据比当班机最后一次续约早 30 分钟以上时（例如当班机长时间传不上数据），备机**不会自动接管**，`ha status` 显示「备机数据落后 N 分钟，没有自动接管」。能救回当班机就先救它；确认要用备机上这份旧数据时，在备机上运行 `ha takeover --force`。当班机只是没有新数据可写不算落后。

当班机重启时要先读到 R2 上的租约才会启动面板；R2 故障期间不要重启当班机。

## R2 密钥和故障

`ha status` 和面板显示「R2 密钥无效或没有权限」说明令牌过期、被撤销或权限不对，和断网不是一回事。

**换密钥**：在 Cloudflare 新建一个令牌（同一个账户、同一个桶），然后**两台各运行一次**，按提示输入新的 Access Key ID 和 Secret（不回显）：

```sh
sudo 404-probe-install ha r2-key
```

它先确认新密钥能读到这套主备的租约、能写入，验证不过什么都不改。通过后重启主备服务，当班机的面板会停几秒。先换当班机，再换备机。旧的加入码里是旧密钥，作废；需要时用 `ha join-code` 重新生成。旧令牌等两台都换好再删。

**R2 永久读不到**（账户停用、桶删了）：两台用同一条命令退出主备，程序自己判断这台是当班机还是备机。

```sh
sudo 404-probe-install ha leave --r2-lost
```

两种情况都先确认一分钟内一直读不到 R2；读得到就什么都不改。两台都不改 R2 上的租约。

- **最后的当班机**恢复成单机。要先让另一台退出主备（在那台运行同一条命令），或关机、卸载。它会确认本机记录是最后的当班机，暂停本机 cloudflared 后确认公网地址上没有别的连接器（Cloudflare 返回 530），再让你输入另一台的节点名。任何一项不符就恢复原样。
- **备机**输入 `local` 确认后删除副本数据和 Server 程序，保留本机 Agent，当班机不受影响。只有本机的 Server 和 cloudflared 都没在运行、且最后记录的当班机不是本机时，才按备机处理。删完可以重新 `ha join` 到另一套主备。中途断了运行 `sudo 404-probe-install ha leave` 接着做完，不需要 R2。

备机先退出后，如果 R2 又恢复了、当班机还开着主备，在当班机运行 `sudo 404-probe-install ha forget-standby`。

## 升级

主备模式下**只能升级备机**。顺序：

1. 在备机上运行安装器升级。
2. 在备机上运行 `sudo 404-probe-install ha takeover`。
3. 回到原来那台（现在是备机）运行安装器升级。
4. 想切回来，在这台运行 `sudo 404-probe-install ha takeover`。

备机升级只换程序，同步进度保留。升级失败换回旧程序。在当班机上运行安装器会直接拒绝并列出这四步。

备机版本比当班机低时不能接手。

没有备机可用又要升级时：先 `ha leave`，升级，再重新开通。

### 升级后数据库迁移失败怎么办

数据库在备机接手、新版本第一次启动时迁移。如果迁移失败、新当班机起不来，原当班机上接手前的数据库保存在 `/var/lib/404-probe-ha/fenced/` 里按任期编号的目录中（只保留最近一次；磁盘不足时不保留）。用它退回旧版本：

1. 在**迁移失败的新当班机**上停掉主备，避免它继续运行：

   ```sh
   sudo systemctl disable --now 404-probe-ha cloudflared
   sudo systemctl stop 404-probe-server
   ```

2. 仍在**迁移失败的新当班机**上退出主备。**要在原当班机恢复服务之前做完**：

   ```sh
   sudo 404-probe-install ha leave
   ```

   它会等约两分钟，确认本机起不来后提示「只清理本机」，输入 `local`。然后清掉迁移失败的 Server 与库：

   ```sh
   sudo 404-probe-install uninstall server --confirm-delete-data
   ```

3. 在**原当班机**上先另存一份旧数据库，再退出主备：

   ```sh
   sudo cp -a /var/lib/404-probe-ha/fenced /root/404-probe-fenced
   sudo 404-probe-install ha leave
   ```

4. 在原当班机上用**旧版本**全新安装单机 Server（公网地址填原来的）：

   ```sh
   curl -fsSL https://github.com/404-git-404/404-probe/releases/download/vX.Y.Z/install.sh | sudo PROBE_404_VERSION=vX.Y.Z bash
   ```

   然后换上旧数据库（`任期` 换成 `/root/404-probe-fenced` 里的目录名）：

   ```sh
   sudo systemctl stop 404-probe-server
   sudo rm -f /var/lib/404-probe/404-probe.db-wal /var/lib/404-probe/404-probe.db-shm
   sudo cp -a /root/404-probe-fenced/任期/404-probe.db* /var/lib/404-probe/
   sudo chown 404-probe:404-probe /var/lib/404-probe/404-probe.db*
   sudo systemctl start 404-probe-server
   ```

5. 启动 cloudflared（`sudo systemctl enable --now cloudflared`），打开面板确认。问题解决后再重新开通。

## 退出

在当班机上运行，整套主备解除，这台恢复成单机（面板停几十秒）：

```sh
sudo 404-probe-install ha leave
```

然后在备机上也运行 `ha leave`，它会删掉副本和 Server 程序，保留本机 Agent。只让备机退出时，直接在备机上运行。两台都退出时先哪台都可以。

当班机上 `ha leave` 只有在它确实正在当班时才会解除整套主备。不能确认时它会说明原因，只清理本机（要输入 `local` 确认），面板和 cloudflared 保持停止，数据库保留。公网地址上已经有一台单机 Server 在服务时（例如别处已经退回单机），它直接走「只清理本机」，不会在这台启动任何东西。

## 换一台新备机

旧备机还能用：在它上面 `ha leave`。
旧备机已经坏了或删了：在当班机上运行

```sh
sudo 404-probe-install ha forget-standby
```

然后在新机器上 `ha join`。被移除的旧机器如果又开起来，需要在它上面运行 `ha leave` 才能重新加入。

## 就近访问

给面板换一个新网址，打开它的人会自动连到离自己近的那一台。两台机器上各多跑一个很小的面板程序，Cloudflare 上跑一个转发脚本（Worker）。原来的网址照常能用，Agent 仍向原来的网址上报。默认是关的。

**要准备什么**

- 主备已经开好，两台都在线、版本相同。
- 原来的网址在 Cloudflare 里开着代理（DNS 记录上是橙色小云朵）。走 Tunnel 的网址本来就是开着的。
- 一个新的面板网址，例如 `panel.example.com`：和现在的网址不同，在同一个 Cloudflare 域名下，域名前面只有一段。
- 能登录 Cloudflare 网页，用来建一个令牌。
- cloudflared 不能太旧，太旧时命令会提示升级。

**开通**：只在当班机运行，备机不用操作。

```sh
sudo 404-probe-install ha nearby on
```

它依次问新网址、两台在面板上显示的名字、Cloudflare 令牌（输入时不显示），列出要做的事，输入 `y` 才开始。

- **令牌**：按屏幕上的链接打开 Cloudflare，五项权限应该已经填好，缺了手动加上。账户和域名两处默认是「全部」，改成只选你这个。
- **位置**：程序自动识别两台机器的位置，查到就直接使用。查不到时可输入纬度和经度。以前手动填过的位置仍会显示，按回车沿用。
- 第一次开通时面板会停几秒。最后打印面板网址，之后可以删掉令牌。
- **开通后用浏览器打开一次新网址，能登录才算好。** 程序的自检走的是原网址那条路，查不出新网址在别处还没生效。

开着就近访问时，当班机重启 Server 面板约停 12 秒（没开时约 6 秒）。

第一次开通中途失败会撤销。重复运行是安全的：换了新备机、状态里写「Worker：需要更新」、机器位置要改，都是再运行一次。

**查看**：两台都能运行，不需要令牌。

```sh
sudo 404-probe-install ha nearby status
```

**关闭**：在当班机运行，要给一次令牌（开通时那个没删就还能用，删了就再建一个）。它删掉开通时建的东西、把现有 Tunnel 改回原样，两台的面板程序和连接器自动停掉。新网址之后打不开，原网址照常用。

```sh
sudo 404-probe-install ha nearby off
```

建不了令牌时用 `ha nearby off --local`：只停两台的程序，并列出要在 Cloudflare 网页上手动删的东西。`on` 和 `off` 也可以用 `--token-file 文件` 读令牌，文件权限必须是 0600。

当班机要 `ha leave` 时，先关掉就近访问。

**免费额度用完会怎样**：Cloudflare 免费版的 Worker 每天有请求次数上限（10 万次，北京时间早上 8 点清零）。用完后面板网址不再挑近的，直接连当班机，当天只是没有就近的效果。两种情况例外：开通结束时提示「还要手动做一步」的，要照做；提示「现有 Tunnel 没有改」的，用完那天新网址打不开，用原来的网址。

**常见问题**

| 现象 | 处理 |
| --- | --- |
| 刚开通，新网址打不开 | 等一两分钟再试 |
| 状态里某一台「不正常」 | 在那台看 `sudo journalctl -u 404-probe-panel -u 404-probe-panel-tunnel -u 404-probe-nearby -n 50 --no-pager` |
| 换了新备机 | `ha join` 之后，在当班机再运行一次 `ha nearby on` |
| 想换一个面板网址 | 先 `ha nearby off`，再 `ha nearby on` |

## 开着主备时不能做的事

| 操作 | 做法 |
| --- | --- |
| 改面板密码 | 在面板里改，或在当班机运行 `sudo 404-probe-install web-password reset`（会重启 Server，面板停几秒）。一分钟内同步到备机 |
| 添加设备、管理域名 | 在面板里做 |
| 卸载 | 先 `ha leave` |
| 当班机退出主备 | 开着就近访问时先 `ha nearby off` |
| 恢复备份 | 先 `ha leave`，恢复后重新开通 |
| 迁移 Server | 不用迁移步骤；用备机接手 |

## 不要克隆或还原开着主备的机器

整机克隆、虚拟机快照还原会产生两份一样的身份或让数据倒退。程序会尽量发现并让多出来的那份停下，但不是所有情况都能发现。

真要还原时：

- **还原当班机**：还原后它会发现数据比记录旧而不启动。确认没有另一份同样的机器在运行后，在它上面运行 `ha takeover --force`，它会换一个新任期、从 R2 重新装数据，原数据库移到一旁保留。
- **还原备机**：让它开机即可，会重新追数据。
- **克隆出了第二份**：关掉多出来的那份，或在它上面运行 `ha leave`（只清理本机）。

## 出问题时

1. 在两台上运行 `ha status`。
2. 看日志：

   ```sh
   sudo journalctl -u 404-probe-ha -n 100 --no-pager
   sudo journalctl -u 404-probe-server -n 100 --no-pager
   ```

3. 常见情况：

| 现象 | 处理 |
| --- | --- |
| 面板打不开，当班机关机了 | 开机等它恢复；或在备机上 `ha takeover --force` |
| 备机「落后」一直很大 | 看备机日志；检查备机网络和磁盘 |
| `ha join` 说版本不一致 | 用当班机的版本号重新运行 join 命令 |
| 提示「另一份相同的安装」 | 有两台一样的机器。关掉多余的，在它上面 `ha leave` |
| 提示「公网地址上已有一台单机 Server 在服务」 | 这台不会启动面板。想保留那台单机：在这台 `ha leave`。想用这台：先停掉那台的 cloudflared，这台会自己恢复 |
| 提示「R2 密钥无效或没有权限」 | 见上面「R2 密钥和故障」 |
| R2 永久读不到了（账户停用、桶删了） | 两台都运行 `ha leave --r2-lost`，见上面「R2 密钥和故障」 |
| 当班机状态里有「更换底库失败」 | 按后面的原因处理（多半是磁盘空间）。期间增量照常同步，半小时后自动再试 |
| 命令中途断了 | 重新运行同一条命令，它会接着做或撤销 |

## 已知限制

- 虚拟机被**带内存**暂停、快照或克隆时，程序察觉不到时间停过。恢复瞬间最多会有一次续约周期（约半分钟）的重叠。
- 关着自动切换时，如果当班机连不上 R2 但仍能对外服务，同时它的一份克隆在公网探测失败的情况下启动，两份会同时服务直到 R2 恢复。所以不要启动主备机器的克隆。
- 不支持两台以上。
