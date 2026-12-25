# CN-Link

**CN-Link 让只支持 WireGuard 客户端的路由器，也能使用 Clash / Mihomo 订阅里的节点。**

例如，你住在海外，家里的电视和机顶盒要通过同一个国内节点联网。路由器能导入 WireGuard 配置，却不能直接导入 Clash 订阅。这时可以在一台 Linux VPS 上部署 CN-Link，把订阅交给它管理，再把它生成的 WireGuard 配置导入路由器。以后换节点、更新订阅或切换备用线路，都可以在网页完成。

[一键安装](#一键安装) · [防火墙](#vps-防火墙) · [首次使用](#首次使用) · [图文教程](docs/user-guide.md) · [排查问题](docs/troubleshooting.md) · [下载版本](https://github.com/Cian-Jiang/cn-link/releases/latest)

```text
家庭设备 → 华硕路由器 → WireGuard 隧道 → VPS 上的 Mihomo → 当前回国节点 → 互联网
```

- **全局转发**　进入隧道的流量统一走选定节点，无需在家里的设备上逐个安装 Clash。
- **优先级与故障切换**　按候选顺序选择出口，优先节点稳定恢复后自动切回。默认全部失效就断网。
- **批量管理**　导入订阅或 YAML 文件，按关键词筛选、测速、排序。保存规则后，符合条件的新节点自动追加到候选末尾。
- **多网址检测**　默认依次检测百度和腾讯，任一连通即通过。支持自定义顺序和逐个测试。

![CN-Link 管理概览，使用模拟节点和演示数据](docs/images/overview.png)

*截图使用隔离环境中的模拟节点，延迟仅供演示。*

## 安装前准备

| 需要什么 | 检查方法 |
| --- | --- |
| 一台 Linux VPS | 有公网 IPv4 或可用的域名，允许 UDP 入站。内核支持 WireGuard，执行 `ls -l /dev/net/tun` 能看到设备。 |
| 一份可用的节点订阅或文件 | 支持 HTTPS 订阅链接、Clash YAML、节点 URI 列表或 Base64 节点列表。CN-Link 不提供节点。请确认服务商允许从 VPS 连接。 |
| 路由器或其他 WireGuard 客户端 | 路由器需要支持 WireGuard **客户端**模式。也可以先用电脑或手机的 WireGuard 客户端测试。 |
| Docker 和 Compose v2 | 执行 `docker compose version` 检查。全新 Debian / Ubuntu 可以按提示尝试安装系统软件源提供的 Docker 和 Compose。 |

支持 `linux/amd64`（x64）、`linux/386`（32 位 x86）、`linux/arm64` 和 `linux/arm/v7`。Docker 会自动选择镜像。实际可用性还取决于目标系统是否提供对应架构的 Docker、Compose 和内核功能。

## 一键安装

用 SSH 登录 VPS，执行下面这条命令。已使用 root 登录时去掉 `sudo`。也可以先[查看安装脚本](install.sh)再运行。

```bash
curl -fsSL https://github.com/Cian-Jiang/cn-link/releases/latest/download/install.sh | sudo bash
```

安装器把文件放在 `/opt/cn-link`，拉取网关和 Mihomo 两个镜像，启动后检查服务状态。首次安装按提示填写以下信息。

| 提示 | 怎么填 |
| --- | --- |
| 公网地址 | 填 VPS 公网 IPv4 或域名，例如 `vpn.example.com`。不带协议和端口。留空时，在下载客户端配置前到网页补填。 |
| WireGuard 端口 | 默认 `51820/UDP`。在云平台安全组和 VPS 防火墙放行这个 UDP 端口。 |
| 管理端口 | 默认 `8080/TCP`，只监听 VPS 本机。**无需向公网开放管理端口。** |
| 管理员密码 | 输入 10–72 字节的密码，或回车自动生成。请保存首次显示的密码。 |
| 网页组件更新助手 | 支持 systemd 和 Python 3.9+ 的主机会询问是否启用。选 y 可从后台更新容器。选 N 也可以正常使用网关。 |

## VPS 防火墙

**默认只需额外开放 51820/UDP，保留已有 SSH 管理入口。** 请同时核对云平台的安全组和 VPS 系统防火墙。安装器不会替你修改安全组。

| 入站端口 | 是否开放 |
| --- | --- |
| `51820/UDP` | 放行给 WireGuard 客户端。改过 `WG_PORT` 就放行实际端口。家庭公网 IP 固定时可在云安全组限定来源。 |
| `22/TCP` 或实际 SSH 端口 | 保留给管理电脑，用于登录和转发后台。 |
| `8080`、`18080`、`7890`、`9090`、`53` | 不为 CN-Link 向公网开放。 |
| `443/TCP`、`80/TCP` | SSH 方式无需开放。只有另配公网 HTTPS 反向代理时才按需开放。 |

例如已启用 UFW 的主机可运行 `sudo ufw allow 51820/udp`。Docker 映射可能绕过 UFW，来源限制请在云安全组落实。完整操作见[安全组、UFW、firewalld 和握手验证](docs/deployment.md#vps-防火墙和云安全组)。

## 首次使用

### 1. 打开管理后台

在**自己电脑**上另开一个终端，执行安装器最后显示的 SSH 命令。假设使用默认端口，将下面的用户名和域名换成自己的。

```sh
ssh -N -L 18080:127.0.0.1:8080 user@vpn.example.com
```

保持这个终端打开，浏览器访问 [http://127.0.0.1:18080](http://127.0.0.1:18080)，输入管理员密码。首次登录时，概览应显示 WireGuard 和 Mihomo 已就绪。**当前出口显示“已阻断”是正常的，还需要选择候选节点。**

### 2. 导入订阅并指定主备节点

1. 打开 **订阅与节点 → 添加订阅**。粘贴订阅链接并选择更新周期，或上传本地 YAML。链接可以定时更新，本地文件用“重新上传”替换。
2. 在“全部节点”的“包含任一组”填写 `上海、广州、深圳`，在“排除任一词”填写 `测试、维护`。点击“检测当前列表”，按延迟升序查看。
3. 勾选合适的节点，点“批量加入”。把首选节点移到候选第一位，备用节点放在后面。**只对列表排序不会改变出口优先级。**
4. 想让后续新增节点自动加入，可以给条件起名，再点“保存筛选并自动加入”。匹配的新节点排在末尾，已有候选顺序不变。

![按城市筛选、检测并批量加入节点](docs/images/nodes.png)

例如，上海排第一、广州排第二。默认每 30 秒检测一轮，先访问百度，失败再试腾讯。任一网址成功即通过。上海连续两轮失败且广州可用时，新连接走广州。上海连续两轮恢复后自动切回。全部失效时默认断网。希望始终禁止直连，请保持“停止互联网访问”选中。

在 **设置 → HTTPS 检测目标** 可更换网址、调整顺序或单独测试。延迟从 VPS 经节点测得，只代表该网址的连通情况。回到概览，确认有当前出口，再继续下一步。

### 3. 接入华硕路由器或手机

1. 打开 **VPN 客户端**，核对公网地址和端口。隧道网段是网关分配 VPN 内部地址的范围。`10.77.0.0/24` 与家中局域网、Docker 和 VPS 私网不重叠时无需修改。
2. 点“添加客户端”，取名“家里路由器”，下载 `.conf`。配置和二维码含私钥，不要公开分享。
3. 以 ASUS TUF Gaming BE6500 为例，在 **VPN → VPN Fusion → Add profile → WireGuard → Upload Config** 导入配置，启用连接，先分配给一台设备。参见[华硕操作说明](https://www.asus.com/au/support/faq/1048282/)。
4. 手机要单独接入时，为手机另建客户端，使用 WireGuard 应用扫码导入。通过同一台路由器上网的家庭设备可以共用路由器的配置。

### 4. 验证网络和断线保护

- 后台查看最近握手和收发流量。在测试设备上核对出口 IP，打开实际要用的网站或视频服务。后台“检测出口”只能验证网关这一段。
- 正式接入全家前，保留一台不走 VPN 的管理设备。在测试环境里移除最后一个候选，检查设备是否断网，加回后检查能否恢复。
- 保持家庭宽带在线，单独测试 VPS 不可达的情况。检查路由器是否回落到本地 WAN，以及 IPv6 和 DNS 是否绕行。导出配置只覆盖 IPv4 默认路由，网关只能控制进入隧道的流量。具体步骤见[家庭侧验证](docs/user-guide.md#5-接入-asus-tuf-gaming-be6500)。

## 日常维护

在 VPS 上进入安装目录后执行以下命令。

```sh
cd /opt/cn-link
docker compose ps                   # 查看服务状态
docker compose logs --tail 50 cn-link  # 查看网关日志
```

- **升级 CN-Link**　先[备份数据库和配置](docs/deployment.md#备份恢复和更新)，再运行同一条一键安装命令。安装器沿用原有 `.env` 和数据卷，重建时会短暂断网。修改 `.env` 不会重置已创建的管理员密码。
- **只更新组件**　在“设置 → 组件更新”手动检查。Mihomo 和容器系统依赖可通过助手更新。WireGuard 随 Linux 内核更新，需要在支持的 VPS 上另行启用。
- **只拉取镜像**　运行 `docker pull ghcr.io/cian-jiang/cn-link:latest`。单个网关镜像还需要配套的 Mihomo 和网络设置，部署请使用同版 [Release](https://github.com/Cian-Jiang/cn-link/releases/latest) 中的 Compose 文件。
- **无法联网**　没握手先查公网地址和 UDP 端口。有握手但没流量先查候选和当前出口。更多情况见[常见问题](docs/troubleshooting.md)。

## 文档

| 想做什么 | 阅读 |
| --- | --- |
| 从网页管理 Mihomo、WireGuard 和系统依赖 | [启用更新助手](docs/deployment.md#启用网页组件更新) · [升级操作](docs/user-guide.md#6-在网页升级组件) |
| 配置端口、管理入口、备份或升级 | [部署和维护](docs/deployment.md) |
| 筛选节点、自动追加、配置网址、接入 ASUS TUF Gaming BE6500 | [图文使用教程](docs/user-guide.md) |
| 排查无出口、测速和连接问题 | [常见问题](docs/troubleshooting.md) |
| 了解项目边界和实现 | [需求](docs/requirements.md) · [技术方案](docs/technical-design.md) · [验证记录](docs/verification.md) |

## 本地开发

完整构建可直接使用 Docker。单独编译时需要 Node.js 24、Go 1.27.5 或更高版本及 C 编译器。先构建前端，Go 会将产物嵌入服务程序。

```sh
(cd web && npm ci && npm run build)
go test .
go build .
```

网关进程会修改所在网络命名空间内的接口、策略路由及 nftables，请只在专属容器内运行。前端开发服务器可以单独预览静态资源，实际 API 联调使用 Compose 构建的同源页面。

## 发布和许可证

推送到 `production` 后，[GitHub Actions](https://github.com/Cian-Jiang/cn-link/actions/workflows/release.yml) 构建四个平台并发布版本标签 `v1.0.<工作流运行序号>` 和 `latest`。每个 GitHub Release 附有固定版本的安装脚本、Compose 配置、更新助手、分架构镜像和对应源码。`main` 上的普通推送不会发布。

CN-Link 原创代码使用 [MIT 许可证](LICENSE)。网关程序直接链接 [Mihomo v1.19.36](https://github.com/MetaCubeX/mihomo/tree/v1.19.36) 的订阅解析模块，组合程序按 [GPLv3](docs/licenses/Mihomo-GPL-3.0.txt) 分发。各第三方组件保留各自许可，见[网页依赖声明](docs/licenses/web.txt)和发行版源码包内的 vendor 目录。
