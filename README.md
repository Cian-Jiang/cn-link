# CN-Link

让支持 WireGuard 的家用路由器使用 Clash / Mihomo 订阅。CN-Link 在一台 Linux VPS 上运行，家里只需导入一份 WireGuard 配置。所有接入设备共用一个回国出口，订阅更新和节点切换都在网页管理。

```text
家庭设备 → 华硕路由器 → WireGuard 隧道 → VPS 上的 Mihomo → 当前回国节点 → 互联网
```

- **全局转发**　进入隧道的流量统一走选定节点，无需在家里的设备上逐个安装 Clash。
- **优先级与故障切换**　按候选顺序选择出口，优先节点稳定恢复后自动切回。默认全部失效就断网。
- **批量管理**　导入订阅或 YAML 文件，按关键词筛选、测速、排序。保存规则后，符合条件的新节点自动追加到候选末尾。
- **多网址检测**　默认依次检测百度和腾讯，任一连通即通过。支持自定义顺序和逐个测试。

![CN-Link 管理概览，使用模拟节点和演示数据](docs/images/overview.png)

*截图使用隔离环境中的模拟节点，延迟仅供演示。*

## 一键安装

适用于 Linux VPS，支持 x64（amd64）、32 位 x86（386）、ARM64 和 ARMv7。需要 WireGuard、TUN 和 Docker Compose v2。全新 Debian / Ubuntu 可按提示尝试安装发行版提供的 Docker 和 Compose。

```bash
curl -fsSL https://github.com/Cian-Jiang/cn-link/releases/latest/download/install.sh | sudo bash
```

1. 根据提示填写 VPS 公网 IPv4 或域名、UDP 端口及管理端口。管理员密码留空会自动生成，请保存终端显示的密码。
2. 放行 WireGuard 的 UDP 端口，默认 51820。在自己的电脑运行安装器给出的 SSH 转发命令，替换用户名和主机地址，打开 [管理后台](http://127.0.0.1:18080)。管理端口仅监听 VPS 本机。
3. 按[图文教程](docs/user-guide.md)导入订阅、选择候选、下载客户端配置。先让一台设备试用，核对出口和断线行为。只有订阅、没有候选时会保持断网。

已安装的用户重新执行同一命令可升级，保留 `/opt/cn-link/.env` 和数据卷。升级会短暂中断连接，建议先[备份](docs/deployment.md#备份恢复和更新)。查看[安装脚本](install.sh)、[环境变量及离线安装](docs/deployment.md)和[所有发行版](https://github.com/Cian-Jiang/cn-link/releases)。

只需下载网关镜像时运行以下命令。完整部署还需要 Compose 中的 Mihomo 和网络配置。

```sh
docker pull ghcr.io/cian-jiang/cn-link:latest
```

**使用范围**　需要自备 VPS 和可用节点。网关只能阻断进入隧道的流量。家庭路由器在 VPN 断开后是否回落到 WAN，需要在实际固件上验证。已在 Docker Desktop 本地导入实际订阅，并用模拟上游验证转发和切换。尚未验证澳洲家庭网络和目标 VPS。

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
