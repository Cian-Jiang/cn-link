# 部署和维护 CN-Link

[项目首页](../README.md) · [使用教程](user-guide.md) · [常见问题](troubleshooting.md)

以下命令都在包含 `compose.yaml` 的项目根目录执行，SSH 转发命令在自己的电脑执行。首次部署只需复制项目源码，保留隐藏文件 `.env.example`，不要把本机的 `.local`、`.env` 或数据库一起上传。

## 一键部署预编译镜像

在支持 WireGuard 和 `/dev/net/tun` 的 Linux VPS 上运行。需要 Bash、curl、Docker 和 Compose v2。没有 Docker 时，安装器可在有 APT 的交互式环境中询问是否安装。若系统仓库没有 Compose v2，请先按 [Docker 官方说明](https://docs.docker.com/engine/install/)安装。

```bash
curl -fsSL https://github.com/Cian-Jiang/cn-link/releases/latest/download/install.sh | sudo bash
```

使用 root 登录时去掉 sudo。也可以先下载并检查脚本再运行。初次安装到 `/opt/cn-link`，默认 UDP 51820、管理端口 8080。密码留空时自动生成。安装器支持的服务器可选择启用网页更新助手，默认不开启内核升级。随后检查[防火墙和云安全组](#vps-防火墙和云安全组)，再按[管理入口](#管理入口)登录。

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

按需放行 VPS 防火墙及云平台的 WireGuard UDP 端口。不要对公网发布 8080、7890 或 9090。健康检查只表示后台可以响应，实际代理状态请看概览。启动期间会短暂显示未就绪。

## VPS 防火墙和云安全组

使用默认配置和 SSH 管理时，**保留现有 SSH 入口，另外放行 51820/UDP 即可**。安装器不会修改云安全组或替你添加 UFW、firewalld 放行规则。若选择安装 Docker，Docker 会自行管理容器端口映射和转发规则。

### 第一步，在云平台控制台添加入站规则

找到绑定该 VPS 公网网卡的安全组、云防火墙或网络防火墙。选入站方向，协议选 UDP，目标端口填 `51820`，源端口保持任意。如果安装时指定了其他 `WG_PORT`，将下面所有示例中的 51820 换成实际对外端口。不要把 UDP 误选成 TCP。

| 目标端口 | 来源和用途 |
| --- | --- |
| 51820/UDP | 家庭路由器连接 WireGuard。固定家庭公网 IPv4 可只允许该地址加 `/32`。家庭公网 IP 动态变化或手机需要漫游时，可允许 `0.0.0.0/0` 访问这一个 UDP 端口，接入仍需要有效客户端密钥。 |
| 现有 SSH 端口，通常为 22/TCP | 保留实际 SSH 端口，尽量限管理来源。若 SSH 已改成 2222，只放行 2222/TCP，转发命令加 `-p 2222`。 |
| 443/TCP、80/TCP | 默认都不需要新增入站规则。只有另配公网 HTTPS 反向代理时才按需开放 443。80 仅在证书验证或 HTTP 跳转需要时开放。 |
| 8080/TCP、18080/TCP | 不对公网开放。8080 是 VPS 回环地址上的管理服务，18080 是自己电脑上的 SSH 转发端口。 |
| 7890、9090、53 | 不为本项目开公网入站。代理、控制接口和隧道 DNS 都在网关内部使用。 |

家庭路由器主动连出，家里一般不需要做入站端口转发。若 VPS 在服务商 NAT 后面，还要确认提供商把外部 UDP 端口映射到 VPS 对应端口。后台导出的公网端口应填写客户端实际访问的外部端口。

### 第二步，检查 VPS 内已有防火墙

仅按主机正在使用的工具操作。保留当前 SSH 会话，先确认另一条 SSH 连接能用。无需为了安装 CN-Link 同时启用两种防火墙，也不要清空已有规则。

**Ubuntu / Debian 使用 UFW 时**，先查看状态。若已启用，允许 WireGuard 的 UDP 流量。

```sh
sudo ufw status verbose
sudo ufw allow 51820/udp
sudo ufw status numbered
```

**使用 firewalld 时**，先确认公网网卡所在区域。示例假定是 public，若结果不同，请替换区域名。实时和永久规则各添加一次。

```sh
sudo firewall-cmd --get-active-zones
sudo firewall-cmd --zone=public --add-port=51820/udp
sudo firewall-cmd --permanent --zone=public --add-port=51820/udp
sudo firewall-cmd --zone=public --query-port=51820/udp
```

**Docker 的端口映射可能绕过 UFW 的入站规则。** 要按家庭 IP 限制来源，优先在云安全组落实，并检查有没有更宽的放行规则。不要将管理端口绑定为 `0.0.0.0`。自定义 nftables 或 Docker 转发规则的主机还要检查容器转发链。参见 [Docker 防火墙说明](https://docs.docker.com/engine/network/packet-filtering-firewalls/#docker-and-ufw)、[Ubuntu UFW 指南](https://documentation.ubuntu.com/server/how-to/security/firewalls/)和 [firewalld 开放端口](https://firewalld.org/documentation/howto/open-a-port-or-service.html)。

### 第三步，检查出站和实际握手

普通允许出站的 VPS 不必另加规则。若限制出站，需允许 DNS 查询、下载镜像和订阅所需的 HTTPS、软件源访问，以及 VPS 到代理节点实际使用的 TCP 或 UDP 端口。节点端口由订阅决定，不能假定全部使用 443。允许相应返回流量。

在安装目录核对实际映射。默认结果应分别包含 `0.0.0.0:51820` 和 `127.0.0.1:8080`。

```sh
cd /opt/cn-link
sudo docker compose port --protocol udp cn-link 51820
sudo docker compose port cn-link 8080
```

命令中的 51820 和 8080 是**容器内端口**，即使自定义宿主机端口，这两条查询命令也保持不变。用手机蜂窝网络或家庭路由器连接 WireGuard，发起访问后查看后台最近握手和收发字节。TCP 端口检测网站不能证明 WireGuard UDP 可用。有握手但无法访问时，先核对候选和出口，再排查 NAT、DNS 和路由。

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
