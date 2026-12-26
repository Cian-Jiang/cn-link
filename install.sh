#!/usr/bin/env bash
# CN-Link Linux installer. Release builds replace "latest" with the exact tag.
set -euo pipefail
umask 077
VERSION=latest
main() {
repo=https://github.com/Cian-Jiang/cn-link/releases
source_dir=''
if [[ ${1:-} == --local ]]; then
  source_dir=$(cd "$(dirname "$0")" && pwd)
  [[ -f $source_dir/Dockerfile && -f $source_dir/compose.yaml ]] || { echo "请在完整源码目录执行 bash install.sh --local" >&2; exit 1; }
fi
dir=/opt/cn-link
die() { echo "CN-Link: $*" >&2; exit 1; }
[[ $(uname -s) == Linux && $EUID == 0 ]] || die "请在 Linux VPS 上以 root 或 sudo 运行。"
[[ -c /dev/net/tun ]] || die "请先在 VPS 上启用 /dev/net/tun。"
case $(uname -m) in
  x86_64|amd64) arch=amd64 ;;
  i?86) arch=386 ;;
  aarch64|arm64) arch=arm64 ;;
  armv7*) arch=armv7 ;;
  *) die "暂不支持该 CPU 架构。" ;;
esac
interactive=false
if [[ ${CN_LINK_NONINTERACTIVE:-0} != 1 ]] && ( : </dev/tty ) 2>/dev/null; then
  interactive=true
fi
ask() {
  local reply=''
  if $interactive; then
    read -r -p "$1 [y/N] " reply </dev/tty
  fi
  [[ $reply == y || $reply == Y ]]
}
port_in_use() {
  local proto=$1 port=$2 bind=${3:-0.0.0.0} flag=t
  [[ $proto == udp ]] && flag=u
  command -v ss >/dev/null 2>&1 || return 1
  ss -H -l"${flag}"n 2>/dev/null | awk -v p=":$port" -v b="$bind" '
    {
      addr = ($1 == "tcp" || $1 == "udp") ? $5 : $4
      if (length(addr) <= length(p) || substr(addr, length(addr) - length(p) + 1) != p) next
      host = substr(addr, 1, length(addr) - length(p))
      sub(/^\[/, "", host)
      sub(/\]$/, "", host)
      sub(/%.*$/, "", host)
      host = tolower(host)
      sub(/^::ffff:/, "", host)
      if (b == "0.0.0.0") {
        if (host == "*" || host == "::" || host ~ /^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$/) found = 1
      } else if (host == b || host == "0.0.0.0" || host == "*" || host == "::") {
        found = 1
      }
    }
    END { exit(found ? 0 : 1) }
  '
}
start_docker() {
  if [[ -d /run/systemd/system ]] && command -v systemctl >/dev/null 2>&1; then
    systemctl enable --now docker
  elif command -v service >/dev/null 2>&1; then
    service docker start || true
  fi
}
install_docker_official() (
  script=$(mktemp)
  trap 'rm -f -- "$script"' EXIT
  curl -fsSL https://get.docker.com -o "$script"
  if [[ -n ${DOCKER_INSTALL_MIRROR:-} ]]; then
    sh "$script" --mirror "$DOCKER_INSTALL_MIRROR"
  else
    sh "$script"
  fi
  start_docker
)
if ! docker compose version >/dev/null 2>&1; then
  if command -v apt-get >/dev/null && ask "未检测到 Docker 或 Compose v2 插件。尝试自动安装？"; then
    apt-get update
    if apt-cache show docker-compose-v2 >/dev/null 2>&1; then
      if command -v docker >/dev/null; then
        apt-get install -y docker-compose-v2
      else
        apt-get install -y docker.io docker-compose-v2
      fi
      start_docker
    elif command -v curl >/dev/null && ask "系统 APT 源未提供 Compose v2。改用 Docker 官方脚本（get.docker.com）安装？"; then
      install_docker_official
    fi
  elif ! command -v apt-get >/dev/null && command -v curl >/dev/null &&
       ask "未检测到 Docker 或 Compose v2 插件。通过 Docker 官方脚本（get.docker.com）安装？"; then
    install_docker_official
  fi
  docker compose version >/dev/null 2>&1 || die "需要 Docker Engine 和 Compose v2 插件。请按 https://docs.docker.com/engine/install/ 安装后重试。"
fi
docker info >/dev/null 2>&1 || die "Docker 未运行。"
if [[ -e $dir ]]; then
  [[ -d $dir && ! -L $dir && -O $dir && -f $dir/.cn-link-install ]] || die "$dir 已存在且不属于本安装器，请先核对目录。"
else
  mkdir -m 700 "$dir"
  touch "$dir/.cn-link-install"
fi
cd "$dir"
tmp=$(mktemp -d "$dir/.install.XXXXXX")
trap 'rm -rf -- "$tmp"' EXIT
read_env_val() {
  [[ -f .env ]] && sed -n "s/^$1=//p" .env | tail -n 1 || true
}
fw_env=${CN_LINK_FIREWALL-}
if [[ -z ${CN_LINK_FIREWALL+x} ]]; then
  saved_fw=$(read_env_val CN_LINK_FIREWALL)
  fw_env=${saved_fw:-1}
fi
fw_env=${fw_env:-1}
github_proxy=${GITHUB_PROXY-$(read_env_val GITHUB_PROXY)}
github_proxy=${github_proxy%/}
docker_mirror=${DOCKER_MIRROR-$(read_env_val DOCKER_MIRROR)}
docker_mirror=${docker_mirror%/}
ghcr_mirror=${GHCR_MIRROR-$(read_env_val GHCR_MIRROR)}
ghcr_mirror=${ghcr_mirror%/}
gh_url() {
  if [[ -n $github_proxy ]]; then
    printf '%s/%s\n' "$github_proxy" "$1"
  else
    printf '%s\n' "$1"
  fi
}
if [[ -n $source_dir ]]; then
  VERSION=dev
  sed 's|^    build: \.$|    image: cn-link-cn-link:latest|' "$source_dir/compose.yaml" > "$tmp/compose.yaml"
  cp "$source_dir/maintenance/"{updater.py,access.sh} "$tmp/"
else
  if [[ $VERSION == latest ]]; then
    url=$(curl -fsSL -o /dev/null -w '%{url_effective}' "$(gh_url "$repo/latest")")
    VERSION=${url##*/}
  fi
  [[ $VERSION =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "发布版本异常。"
  base=$repo/download/$VERSION
  download() { curl --retry 3 -fsSL "$(gh_url "$base/$1")" -o "$tmp/$1"; }
  download compose.yaml
  download updater.py
  download access.sh
fi
source "$tmp/access.sh"
first_install=false
initializing=false
[[ ! -e .env || -f .install-pending ]] && initializing=true
finish_setup=$initializing
# 首装在就绪前中断会留下标记。网关已能使用时按已有安装升级，失败才能回退。
if [[ -f .install-pending && -f .env && -f compose.yaml ]] &&
   docker compose --project-directory "$dir" --env-file .env -p cn-link -f compose.yaml exec -T cn-link \
     wget -q -T 3 -O /dev/null 'http://127.0.0.1:8080/ready?gateway=1' </dev/null >/dev/null 2>&1; then
  rm -f .install-pending
  initializing=false
fi
old_ip=''
old_web=8080
old_mode=local
if [[ ! -e .env ]]; then
  first_install=true
  host=${WG_HOST:-}
  wg=${WG_PORT:-51820}
  password=${ADMIN_PASSWORD:-}
  if $interactive; then
    read -r -p "VPS 公网 IPv4 或域名（可留空，之后在网页填写）[$host] " input </dev/tty
    host=${input:-$host}
    while true; do
      read -r -p "WireGuard UDP 端口（回车用默认值）[$wg] " input </dev/tty
      cand=${input:-$wg}
      if ! [[ $cand =~ ^[1-9][0-9]{0,4}$ ]] || ((cand > 65535)); then
        echo "UDP 端口范围为 1–65535。" >&2
        continue
      fi
      wg=$cand
      if port_in_use udp "$wg" 0.0.0.0; then
        echo "检测到宿主机端口 $wg/UDP 已被占用。" >&2
        ask "仍要使用 $wg/UDP 吗？" || continue
      fi
      break
    done
  fi
  [[ $host =~ ^[a-zA-Z0-9.-]*$ ]] || die "请填写 IPv4 或域名，不带端口。"
  [[ $wg =~ ^[1-9][0-9]{0,4}$ ]] && ((wg <= 65535)) || die "UDP 端口范围为 1–65535。"
else
  echo "保留已有网关配置和数据卷，重建会短暂中断 VPN。"
  host=$(read_env_val WG_HOST)
  wg=$(read_env_val WG_PORT)
  wg=${wg:-51820}
  if [[ -n ${WG_PORT:-} && $WG_PORT != "$wg" ]]; then
    echo "已有安装沿用 $dir/.env 中的 WG_PORT=$wg，本次传入的 $WG_PORT 未生效。" >&2
  fi
  old_ip=$(read_env_val WEB_PUBLIC_IP)
  old_web=$(read_env_val WEB_PORT)
  old_web=${old_web:-8080}
  saved_mode=$(read_env_val WEB_ACCESS_MODE)
  if [[ -n $old_ip ]]; then
    old_mode=public
  elif [[ $saved_mode == proxy ]]; then
    old_mode=proxy
  fi
fi

web=${WEB_PORT:-$old_web}
if [[ -n ${WEB_ACCESS_MODE:-} ]]; then
  case "$WEB_ACCESS_MODE" in
    local)
      [[ -z ${WEB_PUBLIC_IP:-} ]] || die "WEB_ACCESS_MODE=local 不能与非空的 WEB_PUBLIC_IP 同时设置。"
      web_mode=local
      public_ip=''
      ;;
    proxy)
      [[ -z ${WEB_PUBLIC_IP:-} ]] || die "WEB_ACCESS_MODE=proxy 不能与 WEB_PUBLIC_IP 同时设置。"
      web_mode=proxy
      public_ip=''
      ;;
    public)
      web_mode=public
      public_ip=${WEB_PUBLIC_IP-$old_ip}
      ;;
    *)
      die "WEB_ACCESS_MODE 仅支持 local、proxy 或 public。"
      ;;
  esac
else
  public_ip=${WEB_PUBLIC_IP-$old_ip}
  if [[ -n $public_ip ]]; then
    web_mode=public
  elif [[ -n ${WEB_PUBLIC_IP+x} ]]; then
    web_mode=local
  else
    web_mode=$old_mode
  fi
fi
configure=$first_install
if ! $first_install; then
  if [[ -n ${WEB_PUBLIC_IP+x} || -n ${WEB_PORT+x} || -n ${WEB_ACCESS_MODE:-} ]] || ask "修改后台访问方式或端口？"; then
    configure=true
  fi
fi
if $configure && $interactive; then
  if command -v 1pctl >/dev/null 2>&1 || command -v openresty >/dev/null 2>&1 || command -v nginx >/dev/null 2>&1 || command -v caddy >/dev/null 2>&1; then
    echo "提示：检测到本机已安装 1Panel 或常见反向代理服务，推荐选择 2 并在面板或反代中绑定域名和 HTTPS 证书。"
  fi
  default_choice=1
  [[ $web_mode == proxy ]] && default_choice=2
  [[ $web_mode == public ]] && default_choice=3
  cat <<'MENU'
选择后台管理网页的访问方式：
  1) 仅本机访问（默认，通过 SSH 端口转发访问）
  2) 本机监听，交由已有反向代理（1Panel / OpenResty / Nginx / Caddy）
  3) 公网 IPv4 + 内置自签名 HTTPS（无域名或无反代时使用）
MENU
  while true; do
    read -r -p "请输入选项 [1/2/3，回车用 $default_choice] " input </dev/tty
    choice=${input:-$default_choice}
    case "$choice" in
      1) web_mode=local; public_ip=''; break ;;
      2) web_mode=proxy; public_ip=''; break ;;
      3) web_mode=public; break ;;
      *) echo "请输入 1、2 或 3。" >&2 ;;
    esac
  done
  if [[ $web_mode == public ]]; then
    if [[ -z $public_ip ]] && valid_public_ip "$host"; then public_ip=$host; fi
    read -r -p "后台公网 IPv4 [$public_ip] " input </dev/tty
    public_ip=${input:-$public_ip}
    [[ -n $public_ip ]] || die "公网访问需要填写 VPS 的 IPv4 地址。"
  fi
  case "$web_mode" in
    proxy) web_prompt="供反向代理转发的本机 TCP 端口（仅监听 127.0.0.1）" ;;
    public) web_prompt="后台公网 HTTPS TCP 端口" ;;
    *) web_prompt="后台本机 TCP 端口" ;;
  esac
  while true; do
    read -r -p "$web_prompt [$web] " input </dev/tty
    cand=${input:-$web}
    if ! [[ $cand =~ ^[1-9][0-9]{0,4}$ ]] || ((cand > 65535)); then
      echo "后台端口范围为 1–65535。" >&2
      continue
    fi
    web=$cand
    web_bind=127.0.0.1
    [[ $web_mode == public ]] && web_bind=0.0.0.0
    if ($initializing || [[ $web != "$old_web" ]]) && port_in_use tcp "$web" "$web_bind"; then
      echo "检测到宿主机端口 $web/TCP 已被占用（1Panel 或其他服务可能正在使用它）。" >&2
      ask "仍要使用 $web/TCP 吗？" || continue
    fi
    break
  done
fi
[[ $web =~ ^[1-9][0-9]{0,4}$ ]] && ((web <= 65535)) || die "后台端口范围为 1–65535。"
if [[ $web_mode == public && -z $public_ip ]]; then
  die "公网访问模式需要填写 VPS 的公网 IPv4 地址（WEB_PUBLIC_IP）。"
fi
if ! $interactive; then
  if $initializing && port_in_use udp "$wg" 0.0.0.0; then
    echo "警告：检测到宿主机端口 $wg/UDP 可能已被占用。" >&2
  fi
  web_bind=127.0.0.1
  [[ $web_mode == public ]] && web_bind=0.0.0.0
  if ($initializing || [[ $web != "$old_web" ]]) && port_in_use tcp "$web" "$web_bind"; then
    echo "警告：检测到宿主机端口 $web/TCP 可能已被占用。" >&2
  fi
fi
if [[ -n $public_ip ]]; then
  grep -q 'WEB_PUBLIC_IP:' "$tmp/compose.yaml" || die "当前发布版还不支持公网 HTTPS，请使用新版安装包或在源码目录运行 bash install.sh --local。"
  valid_public_ip "$public_ip" || die "后台地址请填写公网 IPv4，不带协议和端口。"
  tls_dir=".local/https/$public_ip"
  prepare_cert "$public_ip" "$tmp"
fi
if $first_install; then
  if $interactive && [[ -z $password ]]; then
    IFS= read -rs -p "管理员密码（10–72 字节，回车自动生成）" password </dev/tty
    echo
  fi
  generated=false
  if [[ -z $password ]]; then
    password=$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
    generated=true
  fi
  size=$(printf %s "$password" | wc -c)
  ((size >= 10 && size <= 72)) && [[ $password != *$'\n'* && $password != *$'\r'* ]] || die "密码需为单行 10–72 字节。"
  # Compose double-quoted values expand dollar signs unless doubled.
  escaped=$(printf %s "$password" | sed 's/\\/\\\\/g;s/"/\\"/g;s/\$/$$/g')
  printf 'WG_HOST=%s\nWG_PORT=%s\nADMIN_PASSWORD="%s"\n' "$host" "$wg" "$escaped" > "$tmp/env"
else
  sed -e '/^WEB_MAPPING=/d' -e '/^WEB_PORT=/d' -e '/^WEB_PUBLIC_IP=/d' \
      -e '/^WEB_ACCESS_MODE=/d' -e '/^CN_LINK_FIREWALL=/d' \
      -e '/^GITHUB_PROXY=/d' -e '/^DOCKER_MIRROR=/d' -e '/^GHCR_MIRROR=/d' .env > "$tmp/env"
fi
if [[ $fw_env == 0 ]]; then echo CN_LINK_FIREWALL=0 >> "$tmp/env"; fi
if [[ -n $github_proxy ]]; then printf 'GITHUB_PROXY=%s\n' "$github_proxy" >> "$tmp/env"; fi
if [[ -n $docker_mirror ]]; then printf 'DOCKER_MIRROR=%s\n' "$docker_mirror" >> "$tmp/env"; fi
if [[ -n $ghcr_mirror ]]; then printf 'GHCR_MIRROR=%s\n' "$ghcr_mirror" >> "$tmp/env"; fi
printf 'WEB_PORT=%s\nWEB_PUBLIC_IP=%s\n' "$web" "$public_ip" >> "$tmp/env"
if [[ $web_mode == proxy ]]; then
  echo 'WEB_ACCESS_MODE=proxy' >> "$tmp/env"
elif [[ -n $public_ip ]]; then
  echo 'WEB_MAPPING=0.0.0.0:${WEB_PORT}:8443' >> "$tmp/env"
fi
unset WEB_MAPPING WEB_ACCESS_MODE ADMIN_PASSWORD WG_HOST WG_PORT WG_BIND WEB_PORT WEB_PUBLIC_IP MIHOMO_VERSION COMPOSE_FILE COMPOSE_PROJECT_NAME
env_file="$tmp/env"
dc() { docker compose --project-directory "$dir" --env-file "$env_file" -p cn-link -f "$1" "${@:2}" </dev/null; }
dc "$tmp/compose.yaml" config -q
mihomo_img=$(dc "$tmp/compose.yaml" config --images | grep -m1 '^metacubex/mihomo:' || true)
mihomo_img=${mihomo_img:-metacubex/mihomo:v1.19.36}
pull_mihomo() {
  if [[ -n $docker_mirror ]]; then
    if docker pull "$docker_mirror/$mihomo_img"; then
      docker tag "$docker_mirror/$mihomo_img" "$mihomo_img"
      return 0
    fi
  fi
  dc "$tmp/compose.yaml" pull mihomo
}
if ! pull_mihomo; then
  if [[ -z $source_dir ]]; then
    echo "Mihomo 镜像仓库不可用，改从 GitHub Release 下载离线包。"
    download "mihomo-$arch.tar.gz"
    docker load -i "$tmp/mihomo-$arch.tar.gz"
  fi
  docker image inspect "$mihomo_img" >/dev/null 2>&1 || die "无法获取 Mihomo 镜像（$mihomo_img）。请检查网络或配置 DOCKER_MIRROR / GITHUB_PROXY。"
fi
local_rollback=false
if [[ -n $source_dir ]]; then
  if docker image inspect cn-link-cn-link:latest >/dev/null 2>&1; then
    docker tag cn-link-cn-link:latest cn-link-cn-link:rollback
    local_rollback=true
  fi
  app_img=cn-link-cn-link:latest
  docker build -t "$app_img" "$source_dir"
else
  app_img="ghcr.io/cian-jiang/cn-link:$VERSION"
  pulled_app=false
  if [[ -n $ghcr_mirror ]] && docker pull "$ghcr_mirror/cian-jiang/cn-link:$VERSION"; then
    docker tag "$ghcr_mirror/cian-jiang/cn-link:$VERSION" "$app_img"
    pulled_app=true
  elif dc "$tmp/compose.yaml" pull cn-link; then
    pulled_app=true
  fi
  if ! $pulled_app; then
    echo "镜像仓库不可用，改从 GitHub Release 下载相同版本。"
    download "cn-link-$arch.tar.gz"
    docker load -i "$tmp/cn-link-$arch.tar.gz"
  fi
fi
mkdir -p maintenance
if $first_install; then touch .install-pending; fi
if [[ -f compose.yaml ]]; then cp compose.yaml compose.previous.yaml; fi
if [[ -f .env ]]; then cp .env "$tmp/previous.env"; fi
backup=''
db_files() {
  docker run --rm --network=none --entrypoint sh --mount "type=volume,src=cn-link_state,dst=/data" \
    --mount "type=bind,src=$backup,dst=/backup" "$app_img" -ec "$1"
}
# 新版会迁移数据库，旧版读不全迁移后的数据。停机后连同日志文件一起备份，供失败时放回。
if ! $initializing && [[ -f compose.yaml ]] && docker volume inspect cn-link_state >/dev/null 2>&1; then
  backup=$(mktemp -d "$dir/.upgrade-backup.XXXXXX")
  env_file="$dir/.env"
  echo "正在停止转发并备份数据库。"
  if ! dc compose.yaml stop || ! db_files '[ ! -e /data/gateway.db ] || cp -a /data/gateway.db* /backup/'; then
    rm -rf -- "$backup"
    dc compose.yaml start || die "数据库备份失败，原服务也未能启动。配置和数据未改动，请检查 docker compose ps。"
    die "数据库备份失败，已重新启动原服务，未做升级。请检查磁盘空间和 Docker。"
  fi
  if [[ ! -s $backup/gateway.db ]]; then rm -rf -- "$backup"; backup=''; fi
fi
mv "$tmp/compose.yaml" compose.yaml
mv "$tmp/env" .env
env_file="$dir/.env"
if $first_install && $generated && $interactive; then printf '初始管理员密码（请保存） %s\n' "$password"; fi
start_gateway() {
  dc compose.yaml up -d --no-build --pull never --force-recreate || return 1
  for i in {1..45}; do
    if dc compose.yaml exec -T cn-link wget -q -T 3 -O /dev/null 'http://127.0.0.1:8080/ready?gateway=1' 2>/dev/null; then return 0; fi
    sleep 2
  done
  return 1
}
if ! start_gateway; then
  if ! $initializing && [[ -f $tmp/previous.env && -f compose.previous.yaml ]]; then
    if [[ -n $backup ]]; then
      # 先在数据卷内备好副本再替换，磁盘写满时不会丢掉现有数据库。
      if dc compose.yaml stop && db_files 'rm -rf /data/.restore; mkdir /data/.restore
        cp -a /backup/gateway.db* /data/.restore/ || { rm -rf /data/.restore; exit 1; }
        rm -f /data/gateway.db /data/gateway.db-journal /data/gateway.db-wal /data/gateway.db-shm
        mv /data/.restore/* /data/; rmdir /data/.restore'; then
        rm -rf -- "$backup"
      else
        echo "未能放回升级前的数据库，副本保留在 $backup。" >&2
      fi
    fi
    if $local_rollback; then
      docker tag cn-link-cn-link:rollback cn-link-cn-link:latest || true
    fi
    mv "$tmp/previous.env" .env
    cp compose.previous.yaml compose.yaml
    dc compose.yaml up -d --no-build --pull never --force-recreate || die "未能恢复原服务，请检查 docker compose ps。"
    die "网关启动失败，已恢复原配置并重新启动，请检查端口占用。"
  fi
  if $initializing; then
    dc compose.yaml logs --tail 20 cn-link >&2 || true
    dc compose.yaml down --remove-orphans >/dev/null 2>&1 || true
    die "首次启动网关未就绪，已保留 $dir/.env 和数据卷。请检查日志和端口占用，再运行安装器续装。初始密码见 .env。如需换 WireGuard 端口，请改 .env 的 WG_PORT 后重跑。若网关曾经启动，登录后同步修改网页的对外端口。"
  fi
  die "网关未就绪，执行 cd $dir && docker compose logs --tail 30 cn-link 检查。"
fi
if [[ -n $backup ]]; then rm -rf -- "$backup"; fi
mv "$tmp/updater.py" "$tmp/access.sh" maintenance/
if [[ $fw_env == 1 ]]; then
  if $finish_setup; then
    open_port "$wg" udp || echo "请手动核对主机防火墙 $wg/UDP。" >&2
  fi
  if [[ -n $public_ip && ( $finish_setup == true || -z $old_ip || $web != "$old_web" ) ]]; then
    open_port "$web" tcp || echo "请手动核对主机防火墙 $web/TCP。" >&2
  fi
fi
rm -f .install-pending
if [[ -n $old_ip && ( -z $public_ip || $web != "$old_web" ) ]]; then
  echo "已取消后台原公网端口映射。请核对旧的 $old_web/TCP 防火墙和安全组规则。"
fi
unit=/etc/systemd/system/cn-link-updater.service
if [[ -d /run/systemd/system ]] && command -v python3 >/dev/null && python3 -c 'import sys; sys.exit(sys.version_info < (3,9))'; then
  if [[ -f $unit ]] && systemctl is-active --quiet cn-link-updater; then
    systemctl restart cn-link-updater
  elif [[ ! -e $unit ]] && ask "启用后台访问设置和组件更新助手？它可管理项目容器及后台防火墙端口，默认不更新宿主机内核。"; then
    cat > "$unit" <<SERVICE
[Unit]
Description=CN-Link component updater
After=docker.service
Requires=docker.service
[Service]
WorkingDirectory=$dir
ExecStart=$(command -v python3) $dir/maintenance/updater.py --project cn-link --env-file .env
Restart=on-failure
RestartSec=5
[Install]
WantedBy=multi-user.target
SERVICE
    systemctl daemon-reload
    systemctl enable --now cn-link-updater
  fi
fi
port=$(dc compose.yaml port --protocol udp cn-link 51820)
if [[ $web_mode == proxy ]]; then
  echo "CN-Link $VERSION 已就绪。云安全组请放行 ${port##*:}/UDP（WireGuard 流量直连此端口，不要经过反向代理）。"
  echo "后台仅监听本机 http://127.0.0.1:$web，请在 1Panel / OpenResty / Nginx / Caddy 中配置 HTTPS 反向代理："
  echo "  - 代理目标：http://127.0.0.1:$web（若反代运行在容器内，需使用 host 网络或可访问宿主机的网络）"
  echo "  - 请求头：确保转发 X-Forwarded-Proto（如 \$scheme），以便登录 Cookie 启用 Secure 标记"
  echo "  - 建议项：允许请求体至少 10M（支持导入最大 8 MiB 订阅文件）。恢复更大的备份时调到 130M，或改走 SSH 隧道。可选将 /ready 返回 404"
  echo "  - 域名提示：若使用 CDN（如 Cloudflare），WireGuard 连接地址（WG_HOST）请勿开启代理，需使用直连解析或公网 IPv4"
  echo "也可随时通过 SSH 隧道维护：ssh -N -L 18080:127.0.0.1:$web user@你的VPS地址"
elif [[ -n $public_ip ]]; then
  echo "CN-Link $VERSION 已就绪。云安全组请放行 ${port##*:}/UDP。"
  echo "云安全组另放行 $web/TCP。浏览器打开 https://$public_ip:$web"
  echo "使用本机生成的证书。首次登录前，请核对以下 SHA-256 指纹。"
  openssl x509 -in "$tls_dir/server.crt" -noout -fingerprint -sha256 -enddate
else
  echo "CN-Link $VERSION 已就绪。云安全组请放行 ${port##*:}/UDP。"
  echo "后台仅监听本机。请在自己的电脑执行 ssh -N -L 18080:127.0.0.1:$web user@你的VPS地址"
  echo "浏览器打开 http://127.0.0.1:18080"
fi
if $finish_setup; then
  echo "初始密码保存在 $dir/.env。先导入订阅并加入候选，再创建 VPN 客户端。"
else
  echo "已有管理员密码、订阅和客户端配置均已保留。"
fi
}
main "$@"
