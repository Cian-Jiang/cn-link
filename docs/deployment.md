# 部署和维护 CN-Link

[项目首页](../README.md) · [使用教程](user-guide.md) · [常见问题](troubleshooting.md)

已发布版本的一键安装无需复制源码。安装后在 VPS 的 `/opt/cn-link` 目录执行维护命令。SSH 转发命令在自己的电脑上执行。

## 一键部署预编译镜像

在支持 WireGuard 和 `/dev/net/tun` 的 Linux VPS 上运行。需要 Bash、curl、Docker 和 Compose v2。没有 Docker 或缺少 Compose v2 时，交互式安装器会优先尝试系统 APT 源中的 `docker-compose-v2`，若不可用或非 APT 系统，可按提示调用 Docker 官方安装脚本（`get.docker.com`，可配合 `DOCKER_INSTALL_MIRROR` 环境变量）。若无法拉取镜像，发布版安装器会自动从 GitHub Release 下载对应架构的 `cn-link` 与 `mihomo` 离线包，也支持通过 `DOCKER_MIRROR`、`GHCR_MIRROR`、`GITHUB_PROXY` 环境变量指定加速源。

```bash
curl -fsSL https://github.com/Cian-Jiang/cn-link/releases/latest/download/install.sh | sudo bash
```

使用 root 登录时去掉 sudo。初次安装时可填写 WireGuard UDP 端口和后台 TCP 端口，直接回车分别使用 51820、8080（安装器会提前检测宿主机端口占用，避免与 1Panel 等已有服务冲突）。密码留空时自动生成。后台访问方式支持三种选择：**1) 仅本机访问（SSH 转发）**、**2) 本机监听供已有反向代理（1Panel / OpenResty / Nginx / Caddy）**、**3) 公网 IPv4 内置自签名 HTTPS**（需要 OpenSSL 1.1.1 或更高版本）。希望以后从网页修改入口或升级时，在“启用后台访问设置和组件更新助手”提示下输入 y。默认不开启宿主机内核升级。随后检查[防火墙和云安全组](#vps-防火墙和云安全组)，再按[管理入口](#管理入口)登录。

**旧版升级**　网页升级只更换网关镜像，不更新宿主机上的助手。v1.2.0 及更早版本的用户请先[备份](#备份恢复和更新)，再在 VPS 上重跑一次上面的安装命令，装上 v1.3.0 的助手和证书脚本。这样，预览证书时才不会改动正在使用的证书，切换失败时才能恢复原证书。现有数据和配置都会保留。v1.0.1 和 v1.0.2 的用户也要这样做，才能使用“后台访问”。

无人值守部署时，在 root 的 Shell 中执行以下示例。可预设 `ADMIN_PASSWORD`。省略时自动生成，非交互模式只写入只有 root 能读取的 `/opt/cn-link/.env`。请勿把密码写进公开脚本。

```sh
curl -fsSL https://github.com/Cian-Jiang/cn-link/releases/latest/download/install.sh -o cn-link-install.sh
CN_LINK_NONINTERACTIVE=1 WG_HOST=vpn.example.com WG_PORT=51820 WEB_PORT=8080 bash cn-link-install.sh
```

首次启动网关失败后，安装器保留 `/opt/cn-link/.env`、Compose 文件和数据卷。排除日志中提示的故障或端口冲突后，再运行同一安装命令即可续装。安装器沿用原密码和端口，成功后按原设置放行防火墙。续装时传入新的 `WG_PORT` 不会生效。要换 WireGuard 端口，请改 `/opt/cn-link/.env` 里的 `WG_PORT`，再重跑安装命令。若网关曾经启动，登录后把网页里的对外端口改成同一个值，再导出客户端配置。请勿删除 `.env` 或数据卷，数据库可能已经记录了初始密码。

再次运行安装器会保留 .env、客户端和订阅，替换 Compose 和更新助手，重建容器。已通过后台单独指定的 Mihomo 版本会沿用。安装器下载好新版镜像后，会停止服务并备份数据库，再启动新版。备份失败时，它会重新启动原服务，不做升级。新版启动失败时，它会放回数据库和原配置，再启动旧版。升级成功或数据库放回后，安装器会删除这份副本。若安装中断或数据库未能放回，副本留在 `/opt/cn-link/.upgrade-backup.*`，其中含私钥和订阅凭据，确认不再需要后请删除。这份副本只用于本次升级，升级前仍请按下文自行备份。安装器不会接管已有源码目录。

手动退回旧版时，先检查 `compose.previous.yaml`，再将它复制为 `compose.yaml` 并执行 `docker compose up -d --force-recreate`。从 v1.3.0 退回 v1.2.0 或更早版本会丢失出口检测结果，需要重新检测。只允许大陆出口时，检测通过前网关会停止转发。订阅、候选、客户端和密码不受影响。

### 手动和离线安装

从[同一发行版](https://github.com/Cian-Jiang/cn-link/releases)下载 `compose.yaml`、对应的 `cn-link-<arch>.tar.gz` 和 `mihomo-<arch>.tar.gz`（支持 `amd64`、`386`、`arm64`、`armv7`）。使用 `docker load -i 文件名` 导入两个镜像。按下表创建 .env，再运行 `docker compose up -d --no-build --pull never`。如需网页更新，将同版 updater.py 和 access.sh（如提供）放进 maintenance 目录，按下文启用。

## 从源码在 Linux VPS 上启动

需要可用的 Docker Compose、内核 WireGuard、nftables、网络命名空间、`/dev/net/tun` 和公网 UDP 入站。容器使用 NET_ADMIN，规则只应用于两个容器共享的网络命名空间。不要改用 host 网络。先确认 VPS、Docker 与家中 LAN 不和默认隧道网段 `10.77.0.0/24` 重叠。

如需用本地源码构建并使用交互式安装流程，在项目根目录执行 `sudo bash install.sh --local`。源码构建不能通过网页直接升级到正式版。

也可以手动部署。在仓库目录首次执行，下列命令只在没有 .env 时创建文件。

```sh
umask 077
test -e .env || cp .env.example .env
```

编辑 `.env`，不要将其提交到仓库。

| 变量 | 用途 |
| --- | --- |
| ADMIN_PASSWORD | 首次创建管理员的密码，10–72 字节。可用 `openssl rand -hex 24` 生成。首次初始化并登录网页修改密码后，可安全清空 `.env` 中的该项，不影响后续重启。 |
| WG_HOST | 客户端连接的 VPS 公网 IPv4 或域名，不带端口。可留空，在 VPN 页面填写后再下载配置。 |
| WG_PORT | 默认 51820，宿主机映射到容器 51820/UDP。首次初始化也用作导出端口。之后改映射时同步调整网页的对外端口，重新导出客户端配置。 |
| WEB_PORT | 管理网页端口，默认 8080/TCP。 |
| WEB_PUBLIC_IP | 安装器使用的公网 IPv4，留空表示仅本机（包括交由已有反向代理的场景）。安装器和助手会同步管理端口映射和证书。 |
| WEB_ACCESS_MODE | 可选。安装器记录的访问模式提示，支持 `local`（默认）、`proxy`（已有反向代理）或 `public`。留空时按 `WEB_PUBLIC_IP` 自动判定。 |
| WG_BIND | 可选。默认 0.0.0.0。本机预览时设为 127.0.0.1，避免对外开放 WireGuard。 |

```sh
docker compose up -d --build
docker compose ps
docker compose logs --tail 30 cn-link
```

源码部署时请自行放行 WireGuard 的 UDP 端口。健康检查只表示后台可以响应，实际代理状态请看概览。启动期间会短暂显示未就绪。

## VPS 防火墙和云安全组

| 安装时填写 | 回车默认值 | 公网入站 |
| --- | --- | --- |
| WireGuard 端口 `WG_PORT` | `51820/UDP` | 放行实际填写的 UDP 端口，供家庭路由器连接（直连宿主机，不要经过反向代理） |
| 后台端口 `WEB_PORT` | `8080/TCP` | 仅在选择“公网 IPv4 自签名 HTTPS”时放行实际填写的 TCP 端口；仅本机和反向代理模式均不放行 |

**VPS 本机**　安装器会为运行中的 UFW 或 firewalld 添加所需规则，两者同时运行时优先处理 firewalld。首次安装放行 WireGuard UDP 端口，启用公网后台或修改其端口时放行相应 TCP 端口。不会启用已关闭的防火墙或清空原有规则。要自行管理防火墙，可用 `sudo CN_LINK_FIREWALL=0 bash install.sh --local`。

**云安全组**　在服务商控制台放行同样的入站端口。例如 WireGuard 选 `52987`，公网后台选 `19874`，则放行 `52987/UDP` 和 `19874/TCP`。只在本机访问时无需为后台添加云规则。建议只允许自己的管理来源 IP 访问后台。[Docker 端口映射可能绕过 UFW](https://docs.docker.com/engine/network/packet-filtering-firewalls/#docker-and-ufw)，请在云安全组落实来源限制。

## 管理入口

### 公网 IPv4 加自定义端口

1. 安装完成时保存终端打印的 HTTPS 地址、证书 SHA-256 指纹和到期日。每个公网 IPv4 对应一份本机生成的自签名证书，无需打开额外端口。浏览器首次访问通常会提示证书不受信任。
2. 在浏览器中打开安装器给出的地址，例如 `https://203.0.113.10:19874`。在证书详情中查看 **证书 SHA-256 指纹**，与安装终端显示的值完整核对。确认一致后，按浏览器提供的方式信任这份证书，再输入管理员密码。若浏览器无法查看指纹、证书已过期或指纹不匹配，请停止登录并核对 VPS 配置。
3. 在 VPS 终端可随时重新查询指纹。请将示例 IPv4 替换为后台地址。

```sh
sudo openssl x509 -in /opt/cn-link/.local/https/203.0.113.10/server.crt -noout -fingerprint -sha256 -enddate
```

证书有效期 365 天。网页“设置 → 后台访问”会显示证书到期日与剩余天数，支持点击“续签证书”（预览新指纹并在 3 分钟内登录确认，失败自动回滚）以及按需开启“到期前 30 天自动续签证书”（换证后指纹会变化）。安装器在同一 IP 下复用有效证书，剩余不足一天时再次运行安装器会重新生成。更换 IP 或证书后，需重新核对指纹。不同设备可能需要分别信任。证书目录包含私钥 `server.key`，请勿共享。公网模式只提供 HTTPS，明文 HTTP 无法登录。

**更改端口或关闭公网入口**　新版网关和宿主机助手都已就绪时，直接使用[设置 → 后台访问](user-guide.md#7-在网页更改管理入口)。预览时，助手复用剩余有效期超过一天的证书，或把新证书暂存在运行目录之外。取消预览不会改变原入口、证书或私钥。确认后助手才会备份原配置和需要替换的证书，再应用修改并重建容器。开启公网或更改公网地址、端口时，只有通过新 HTTPS 入口成功登录才会保留修改。网关启动失败、端口映射失败或公网入口就绪后 3 分钟内没有成功登录，助手会尝试恢复旧配置和原证书。若助手意外中断并留有未完成记录，下次启动会先恢复。只切换到本机时，助手核对本机映射和网关状态，通过后不会要求再次登录确认。

如果没有启用新版助手，仍可重新运行安装器，选择“修改后台访问方式或端口”。关闭公网或更换端口后，旧的端口映射会取消。为避免误删共用规则，助手和安装器都不会删除旧的防火墙或云安全组规则，请按需清理。

非交互安装可设置：

- 公网 IPv4 自签名 HTTPS：`CN_LINK_NONINTERACTIVE=1 WEB_PUBLIC_IP=203.0.113.10 WEB_PORT=19874`
- 已有反向代理（仅监听本机）：`CN_LINK_NONINTERACTIVE=1 WEB_ACCESS_MODE=proxy WEB_PORT=18080`
- 切回仅本机 SSH 访问：显式设置 `WEB_PUBLIC_IP=` 或 `WEB_ACCESS_MODE=local`；重新运行时省略这些变量会沿用原值。

### 已有反向代理（1Panel / OpenResty / Nginx / Caddy）

如果 VPS 已安装 1Panel（带 OpenResty）或其他反向代理，安装器中选择 **2) 本机监听，交由已有反向代理**，并选一个未被占用的本机端口（如 `18080`）。后台仅监听 `127.0.0.1:<WEB_PORT>`，不会直接暴露明文端口，也不会和 OpenResty 抢占 80/443。

**1Panel + OpenResty 配置步骤**

1. 在 1Panel 的 **网站 → 网站 → 创建网站** 中选择 **反向代理**。
2. **主域名**填写你的管理域名，**代理地址**填写 `http://127.0.0.1:<WEB_PORT>`（例如 `http://127.0.0.1:18080`）。1Panel 应用商店默认安装的 OpenResty 使用 `host` 网络，可直接访问宿主机 `127.0.0.1`；若手动改过 OpenResty 网络模式，请确认其能访问宿主机。
3. 为该站点申请并启用 HTTPS 证书（如 Let's Encrypt），建议开启“强制 HTTPS”。
4. 确认反代配置转发了 `X-Forwarded-Proto`（1Panel 默认模板已包含），使登录会话 Cookie 自动启用 `Secure` 标记；如需上传较大订阅文件，确保 `client_max_body_size` 不小于 `10m`。要在网页恢复超过 10 MiB 的备份，请调到 `130m`，或改走 [SSH 隧道](#仅本机访问)。
5. （可选）在站点的反向代理/配置文件中添加 `location = /ready { return 404; }`，避免健康检查探针暴露给公网；也可按需叠加 1Panel 的 IP 白名单或 WAF。
6. **WireGuard 端口与域名提醒**：WireGuard 走独立 UDP 端口（默认 `51820/UDP`），不要用 OpenResty 转发，只需在 1Panel 防火墙与云安全组放行该 UDP 端口。如果域名接入了 Cloudflare 等 CDN 代理，网页管理后台可以走代理，但 WireGuard 客户端连接地址（`WG_HOST`）请使用直连解析（灰云）或直接填写 VPS 公网 IPv4。

**通用 Nginx / OpenResty 参考片段**

```nginx
client_max_body_size 10m;  # 恢复较大的备份时改为 130m

location = /ready {
    return 404;
}

location / {
    proxy_pass http://127.0.0.1:18080;
    proxy_set_header Host $host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;
}
```

> 反代模式下，CN-Link 看到的直连来源地址为宿主机回环/网桥地址，登录错误限流（每分钟 10 次）会共享同一计数窗口。建议配合 1Panel / 反代的访问控制或 IP 白名单使用。通过“设置 → 组件更新”升级 CN-Link 时，原有本机端口和反向代理配置会自动保留。

### 仅本机访问

后台只监听 VPS 本机。将下面的占位地址和后台端口换成实际值，在自己电脑上执行，再打开[本机入口](http://127.0.0.1:18080)。

```sh
ssh -N -L 18080:127.0.0.1:8080 user@vps.example.com
```

### 首次登录

使用初始化密码登录，在设置里修改密码。打开概览，检查 WireGuard 和 Mihomo 是否就绪。空候选列表会使网关阻断流量，这是初始状态。接下来按[使用教程](user-guide.md)导入节点并配置路由器。

## 备份、恢复和更新

平时可在网页“设置 → 备份与恢复”下载加密备份，也可在那里恢复，步骤见[备份与恢复](backup.md)。网页打不开，或想保存完整数据库时，再用下面的命令。

SQLite 位于 cn-link 容器的 `/srv/data/gateway.db`，包含管理密码散列、WireGuard 私钥、订阅地址及代理凭据。数据卷未做应用层加密。请限制宿主机访问，在受保护的位置加密存放备份。core 卷中的启动配置可从数据库重新生成。

停机后备份，保存好对应版本的 .env。停止服务会中断 VPN。

```sh
umask 077
docker compose stop
docker compose cp cn-link:/srv/data/gateway.db ./gateway-backup.db
docker compose start
```

恢复到新环境时先放好 .env，运行 `docker compose create --build` 创建停止状态的服务，再用 `docker compose cp ./gateway-backup.db cn-link:/srv/data/gateway.db` 写入并执行 `docker compose up -d`。覆盖已有数据前另存当前数据库。恢复后核对客户端授权和实际出口，旧备份可能包含已废止的密钥。

升级前备份。更新源码后执行 `docker compose up -d --build --force-recreate`，两容器一起重建以共享同一网络。普通停止使用 `docker compose down`，不要附加删除数据卷的参数。


从单网址版本升级后，检测列表默认使用百度和腾讯。如果旧版填过自定义网址，请在设置中重新添加并保存。升级前先记下原网址。

### 升级到 v1.3.0 后核对

1. 刷新所有已打开的后台页面，再用原密码登录。旧页面即使密码正确，也会停在登录页。
2. 从 v1.2.0 或更早版本升级，且只在网页点过升级的，请在 VPS 上[重跑一次安装命令](#一键部署预编译镜像)，更新助手。使用 systemd 且助手正在运行时，安装器会重启助手。你在前台运行助手，或已停止助手时，请自行重启。
3. 在概览核对 WireGuard、Mihomo 和实际出口。

### 从 v1.0.4 之前的版本升级后核对

1. 在“设置 → 组件更新”核对运行版本。回到概览，确认 WireGuard、Mihomo 和实际出口。只重启网关可能使代理仍留在旧网络环境，手动重建时请按上文一起重建两个服务。
2. 检查“订阅与节点 → 出口优先级”。旧版导入的节点如果仍把提供方写在原名里，可刷新对应在线订阅，或在原文件来源重新上传。核对节点和候选变化后再保存新的筛选。
3. 默认不限地区，出口定时查询默认关闭。需要大陆限制时，先按[出口检测教程](user-guide.md#出口检测和地区限制)确认主备。公网 ping 已阻断，请用实际应用验证网络。
4. 发行镜像自带 DB-IP Lite 初始库。源码构建需要能访问 `download.db-ip.com`。手动更新的地址库保存在数据卷中，单独备份 `gateway.db` 不包含库文件。恢复后核对地址库版本和节点地区。

## 在网页升级 CN-Link

通过发行版安装并启用助手后，进入“设置 → 组件更新 → 检查更新”。助手查询 GitHub 最新正式版。点击“升级 CN-Link”并确认后，助手先下载指定版本的官方镜像，下载失败时原服务继续运行。重启后请刷新所有已打开的后台页面，再用原管理员密码登录。网页升级不会更新助手本身，v1.2.0 及更早版本的用户还要[重跑一次安装命令](#一键部署预编译镜像)。

助手只替换当前 Compose 中的 CN-Link 镜像版本，保留 .env、端口、Mihomo 版本、数据库和 WireGuard 密钥。它会在停机后备份数据卷中的数据库和日志，再检查新版镜像、WireGuard 和 Mihomo。失败时恢复旧版 Compose、旧镜像和数据库。若助手在升级中退出，重新启动后会先尝试恢复。健康检查不测试家庭公网线路。网页升级不执行远程宿主机脚本，源码构建和自定义部署仍按各自方式维护。

默认安装下最近一次升级前的数据保存在 `/opt/cn-link/.local/updates/cn-link/app-backup/`，含私钥和订阅凭据。仅允许管理员访问。下次升级会替换这份副本。若自动恢复未完成，请保留该目录，检查 `sudo journalctl -u cn-link-updater -n 50`，排除磁盘或 Docker 故障后执行 `sudo systemctl restart cn-link-updater`。请勿删除正在恢复的数据卷。


## 启用网页组件更新

网页始终可以查看运行版本。要让网页执行升级，在宿主机上启动项目自带的更新助手。需要 Python 3.9 或更高版本和 Docker Compose。助手没有网络监听端口，网页容器只写入固定任务目录、读取结果。不要把 Docker socket 挂给管理后台。助手本身有 Docker 操作权限，请确保项目、配置和助手脚本只能由受信任的管理员修改。网页访问设置还需要同版本的 `maintenance/access.sh`，开启 HTTPS 需安装 OpenSSL。安装时选择 `CN_LINK_FIREWALL=0` 的部署也会跳过助手的自动放行。

以下示例假设项目在 `/opt/cn-link`，Compose 项目名为 `cn-link`，环境文件为项目根目录的 `.env`。在项目目录执行 `docker compose ps` 核对名称。自定义部署时，助手的 `--project` 和 `--env-file` 必须与原部署一致。使用项目自带的 compose.yaml，助手不会加载额外的 Compose 覆盖文件。

首次可在宿主机前台运行，按 Ctrl+C 停止。停止助手不会关闭网关。

```sh
cd /opt/cn-link
python3 maintenance/updater.py --project cn-link --env-file .env
```

打开“设置 → 组件更新”，检查助手是否在线。需要开机启动时，在使用 systemd 的 VPS 上创建 `/etc/systemd/system/cn-link-updater.service`。以下服务以 root 运行，仅在项目目录及其父目录由管理员控制时使用。不要与前台助手同时运行。

```ini
[Unit]
Description=CN-Link component updater
After=docker.service
Requires=docker.service

[Service]
WorkingDirectory=/opt/cn-link
ExecStart=/usr/bin/python3 /opt/cn-link/maintenance/updater.py --project cn-link --env-file .env
Restart=on-failure
RestartSec=5

[Install]
WantedBy=multi-user.target
```

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now cn-link-updater
sudo journalctl -u cn-link-updater -n 30
```

### 允许安装 Linux 内核包（可选）

CN-Link 使用 Linux 内核中的 WireGuard。Docker Desktop 的虚拟机内核随 Docker Desktop 维护。VPS 上默认只开放容器更新。对于自己管理的 Debian / Ubuntu 主机，先核实系统当前使用的内核元包。

```sh
uname -r
dpkg-query -W 'linux-image-*' 'linux-generic*' 'linux-virtual*'
python3 maintenance/updater.py --help
```

只有确认正在使用的元包已安装、在助手支持列表中，且有主机维护入口和备份时，才在服务的 ExecStart 末尾增加对应参数。例如 Debian 使用 `linux-image-amd64` 时增加 `--kernel-package linux-image-amd64`。修改后执行 `sudo systemctl daemon-reload` 和 `sudo systemctl restart cn-link-updater`。云厂商专用内核、共享内核 VPS 及其他发行版请交给宿主机或服务商维护，不要为了启用按钮而换内核系列。

启用后，网页检查会刷新 APT 索引。确认安装时，助手核对已安装版本和候选版本，只请求升级指定元包及所需依赖，禁止删除软件包。安装可能触发系统维护脚本。助手不会重启主机，也不自动回滚系统内核。另选维护时间重启，用 `uname -r` 核实运行内核，再检查握手、出口和断线保护。保留旧内核和 VPS 控制台入口以便恢复。

### 维护失败时

如果执行中断，先检查 `docker compose ps` 和助手日志。Mihomo 的版本写在环境文件的 `MIHOMO_VERSION`，不要再通过 Shell 覆盖这个变量。必要时改回上次可用的正式版，执行 `docker compose up -d --no-deps --force-recreate mihomo`。系统依赖重建失败可按备份章节恢复原项目版本和配置。升级过程中不要同时手动修改环境文件、重建服务或清理镜像。


## 维护发布说明

在 [CHANGELOG.md](../CHANGELOG.md) 的“未发布”下记录用户能感知的变化。打标签前，将该标题改成与标签一致的二级标题，例如 `## v1.2.1`。发布流程优先读取对应版本，找不到时会提示并读取“未发布”一节。
