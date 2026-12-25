# 部署和维护 CN-Link

[项目首页](../README.md) · [使用教程](user-guide.md) · [常见问题](troubleshooting.md)

一键安装无需复制源码。安装后在 VPS 的 `/opt/cn-link` 目录执行维护命令。SSH 转发命令在自己的电脑上执行。

## 一键部署预编译镜像

在支持 WireGuard 和 `/dev/net/tun` 的 Linux VPS 上运行。需要 Bash、curl、Docker 和 Compose v2。没有 Docker 时，安装器可在有 APT 的交互式环境中询问是否安装。若系统仓库没有 Compose v2，请先按 [Docker 官方说明](https://docs.docker.com/engine/install/)安装。

```bash
curl -fsSL https://github.com/Cian-Jiang/cn-link/releases/latest/download/install.sh | sudo bash
```

使用 root 登录时去掉 sudo。初次安装时可填写 WireGuard UDP 端口和后台 TCP 端口，直接回车分别使用 51820、8080。密码留空时自动生成。希望以后从网页升级时，在“启用网页组件更新助手”提示下输入 y。默认不开启宿主机内核升级。随后检查[防火墙和云安全组](#vps-防火墙和云安全组)，再按[管理入口](#管理入口)登录。

无人值守部署时，在 root 的 Shell 中执行以下示例。可预设 `ADMIN_PASSWORD`。省略时自动生成，非交互模式只写入只有 root 能读取的 `/opt/cn-link/.env`。请勿把密码写进公开脚本。

```sh
curl -fsSL https://github.com/Cian-Jiang/cn-link/releases/latest/download/install.sh -o cn-link-install.sh
CN_LINK_NONINTERACTIVE=1 WG_HOST=vpn.example.com WG_PORT=51820 WEB_PORT=8080 bash cn-link-install.sh
```

再次运行安装器会保留 .env、客户端和订阅，替换 Compose 和更新助手，重建容器。已通过后台单独指定的 Mihomo 版本会沿用。升级前在安装目录按下文备份。若要还原前一个 Compose 文件，先检查 `compose.previous.yaml`，再将它复制为 `compose.yaml` 并执行 `docker compose up -d --force-recreate`。安装器不会接管已有源码目录。

### 手动和离线安装

从[同一发行版](https://github.com/Cian-Jiang/cn-link/releases)下载 `compose.yaml` 和对应的 `cn-link-amd64.tar.gz`、`cn-link-386.tar.gz`、`cn-link-arm64.tar.gz` 或 `cn-link-armv7.tar.gz`。使用 `docker load -i 文件名` 导入网关。完全离线时还需在联网设备上为目标架构拉取 Compose 指定的 Mihomo 镜像，使用 docker save 导出并在 VPS 上 docker load。按下表创建 .env，再运行 `docker compose up -d --no-build --pull never`。如需网页更新，将同版 updater.py 放进 maintenance 目录，按下文启用。

## 从源码在 Linux VPS 上启动

需要可用的 Docker Compose、内核 WireGuard、nftables、网络命名空间、`/dev/net/tun` 和公网 UDP 入站。容器使用 NET_ADMIN，规则只应用于两个容器共享的网络命名空间。不要改用 host 网络。先确认 VPS、Docker 与家中 LAN 不和默认隧道网段 `10.77.0.0/24` 重叠。

在仓库目录首次执行，下列命令只在没有 .env 时创建文件。

```sh
umask 077
test -e .env || cp .env.example .env
```

编辑 `.env`，不要将其提交到仓库。

| 变量 | 用途 |
| --- | --- |
| ADMIN_PASSWORD | 首次创建管理员的密码，10–72 字节。可用 `openssl rand -hex 24` 生成。后续在网页修改，修改 .env 不会重置数据库里的密码。 |
| WG_HOST | 客户端连接的 VPS 公网 IPv4 或域名，不带端口。可留空，在 VPN 页面填写后再下载配置。 |
| WG_PORT | 默认 51820，宿主机映射到容器 51820/UDP。首次初始化也用作导出端口。之后改映射时同步调整网页的对外端口，重新导出客户端配置。 |
| WEB_PORT | 管理网页绑定宿主机 127.0.0.1，默认 8080/TCP。 |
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
| WireGuard 端口 `WG_PORT` | `51820/UDP` | 放行实际填写的 UDP 端口，供家庭路由器连接 |
| 后台端口 `WEB_PORT` | `8080/TCP` | 无需放行，后台只在 VPS 的 `127.0.0.1` 监听 |

**VPS 本机**　首次安装成功后，脚本会为已运行的 UFW 添加 IPv4 UDP 规则，或为 firewalld 默认 IPv4 路由对应的区域添加即时和永久规则。两者同时运行时优先处理 firewalld。不会启用已关闭的防火墙、清空规则或放行管理端口。仅有自定义防火墙、无法识别区域或添加失败时，安装器会提示手动核对。已有配置的升级不会改防火墙。要自行管理规则，可以下载脚本后执行 `sudo CN_LINK_FIREWALL=0 bash install.sh`。

**云安全组**　在服务商控制台为 VPS 添加一条 UDP 入站规则，目标端口填实际的 `WG_PORT`。例如选了 `52987`，就放行 `52987/UDP`。如果只允许固定家庭公网 IPv4 连接，可将来源限定为该地址加 `/32`。[Docker 映射可能绕过 UFW](https://docs.docker.com/engine/network/packet-filtering-firewalls/#docker-and-ufw)，建议在云安全组落实来源限制。

**核对映射**　在安装目录运行 `sudo docker compose ps`，检查显示的宿主机端口。用路由器或手机连接后，在网页查看最近握手和流量。若以后更换端口，修改 .env 并重建容器。更换 WireGuard 端口还要同步修改防火墙、云安全组和网页的公网端口，重新导出客户端配置。

## 管理入口

第一次可从自己的电脑通过 SSH 访问。将下面的占位地址换成真实 VPS，浏览器打开 [本机入口](http://127.0.0.1:18080)。

```sh
ssh -N -L 18080:127.0.0.1:8080 user@vps.example.com
```

如需手机直接管理，将域名指向 VPS，由同机 HTTPS 反向代理转发到 `127.0.0.1:8080`，保留 Host 并覆盖 `X-Forwarded-Proto` 为 `https`。例如使用已部署的 Caddy 时，可在其配置中加入下列站点并换成自己的域名。

```caddyfile
gateway.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

证书和域名由反向代理管理，Compose 不代办。保留一个不依赖本 VPN 的维护入口，例如未加入 VPN 的电脑或手机蜂窝网络。

### 首次登录

使用初始化密码登录，在设置里修改密码。打开概览，检查 WireGuard 和 Mihomo 是否就绪。空候选列表会使网关阻断流量，这是初始状态。接下来按[使用教程](user-guide.md)导入节点并配置路由器。

## 备份、恢复和更新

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

## 在网页升级 CN-Link

通过发行版安装并启用助手后，进入“设置 → 组件更新 → 检查更新”。助手查询 GitHub 最新正式版。点击“升级 CN-Link”并确认后，助手先下载指定版本的官方镜像，下载失败时原服务继续运行。重启后需要重新登录网页，使用原管理员密码。

助手只替换当前 Compose 中的 CN-Link 镜像版本，保留 .env、端口、Mihomo 版本、数据库和 WireGuard 密钥。它会在停机后备份数据卷中的数据库和日志，再检查新版镜像、WireGuard 和 Mihomo。失败时恢复旧版 Compose、旧镜像和数据库。若助手在升级中退出，重新启动后会先尝试恢复。健康检查不测试家庭公网线路。网页升级不执行远程宿主机脚本，源码构建和自定义部署仍按各自方式维护。

默认安装下最近一次升级前的数据保存在 `/opt/cn-link/.local/updates/cn-link/app-backup/`，含私钥和订阅凭据。仅允许管理员访问。下次升级会替换这份副本。若自动恢复未完成，请保留该目录，检查 `sudo journalctl -u cn-link-updater -n 50`，排除磁盘或 Docker 故障后执行 `sudo systemctl restart cn-link-updater`。请勿删除正在恢复的数据卷。

**v1.0.1 用户**　先备份，再在原 VPS 上执行一次本文开头的一键安装命令。已有 .env 和数据卷会保留。提示启用更新助手时选 y。此处为首次接入，网页自动回滚从之后的网页升级开始生效。

## 启用网页组件更新

网页始终可以查看运行版本。要让网页执行升级，在宿主机上启动项目自带的更新助手。需要 Python 3.9 或更高版本和 Docker Compose。助手没有网络监听端口，网页容器只写入固定任务目录、读取结果。不要把 Docker socket 挂给管理后台。助手本身有 Docker 操作权限，请确保项目、配置和助手脚本只能由受信任的管理员修改。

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
