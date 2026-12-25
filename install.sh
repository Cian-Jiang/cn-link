#!/usr/bin/env bash
# CN-Link Linux installer. Release builds replace "latest" with the exact tag.
set -euo pipefail
umask 077
VERSION=latest
repo=https://github.com/Cian-Jiang/cn-link/releases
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
# Use only an already active firewall. Never enable one or change default policies.
open_wireguard() {
  local port=$1 iface zone status
  if command -v firewall-cmd >/dev/null && firewall-cmd --state >/dev/null 2>&1; then
    iface=$(ip -4 route show default | awk '/^default/ {for(i=1;i<NF;i++) if($i=="dev"){print $(i+1);exit}}') || return 1
    [[ -n $iface ]] || return 1
    if ! zone=$(LC_ALL=C firewall-cmd --get-zone-of-interface="$iface"); then
      [[ $zone == "no zone" ]] || return 1
      zone=$(firewall-cmd --get-default-zone) || return 1
    fi
    [[ -n $zone && $zone != "no zone" ]] || return 1
    firewall-cmd --zone="$zone" --add-port="$port/udp" || return 1
    firewall-cmd --permanent --zone="$zone" --add-port="$port/udp" || return 1
    echo "firewalld 已在 $zone 区域放行 $port/UDP。"
  elif command -v ufw >/dev/null && status=$(LC_ALL=C ufw status) && [[ $status == "Status: active"* ]]; then
    ufw allow proto udp from 0.0.0.0/0 to any port "$port" || return 1
    echo "UFW 已放行 $port/UDP。"
  else
    echo "未检测到运行中的 UFW 或 firewalld。如有其他主机防火墙，请核对 $port/UDP。"
  fi
}
if ! docker compose version >/dev/null 2>&1; then
  if ! command -v docker >/dev/null && command -v apt-get >/dev/null && ask "没有 Docker。通过系统 APT 安装 Docker 和 Compose？"; then
    apt-get update
    if apt-cache show docker-compose-v2 >/dev/null 2>&1; then
      apt-get install -y docker.io docker-compose-v2
    else
      apt-get install -y docker.io docker-compose
    fi
    systemctl enable --now docker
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
if [[ $VERSION == latest ]]; then
  url=$(curl -fsSL -o /dev/null -w '%{url_effective}' "$repo/latest")
  VERSION=${url##*/}
fi
[[ $VERSION =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "发布版本异常。"
base=$repo/download/$VERSION
download() { curl --retry 3 -fsSL "$base/$1" -o "$tmp/$1"; }
download compose.yaml
download updater.py
first_install=false
if [[ ! -e .env ]]; then
  first_install=true
  host=${WG_HOST:-}
  wg=${WG_PORT:-51820}
  web=${WEB_PORT:-8080}
  password=${ADMIN_PASSWORD:-}
  if $interactive; then
    read -r -p "VPS 公网 IPv4 或域名（可留空，之后在网页填写）[$host] " input </dev/tty
    host=${input:-$host}
    read -r -p "WireGuard UDP 端口（回车用默认值）[$wg] " input </dev/tty
    wg=${input:-$wg}
    read -r -p "后台 TCP 端口（仅本机，回车用默认值）[$web] " input </dev/tty
    web=${input:-$web}
    if [[ -z $password ]]; then
      IFS= read -rs -p "管理员密码（10–72 字节，回车自动生成）" password </dev/tty
      echo
    fi
  fi
  [[ $host =~ ^[a-zA-Z0-9.-]*$ ]] || die "请填写 IPv4 或域名，不带端口。"
  for port in "$wg" "$web"; do
    [[ $port =~ ^[1-9][0-9]{0,4}$ ]] && ((port <= 65535)) || die "端口范围为 1–65535。"
  done
  generated=false
  if [[ -z $password ]]; then
    password=$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')
    generated=true
  fi
  size=$(printf %s "$password" | wc -c)
  ((size >= 10 && size <= 72)) && [[ $password != *$'\n'* && $password != *$'\r'* ]] || die "密码需为单行 10–72 字节。"
  # Compose double-quoted values expand dollar signs unless doubled.
  escaped=$(printf %s "$password" | sed 's/\\/\\\\/g;s/"/\\"/g;s/\$/$$/g')
  printf 'WG_HOST=%s\nWG_PORT=%s\nWEB_PORT=%s\nADMIN_PASSWORD="%s"\n' "$host" "$wg" "$web" "$escaped" > "$tmp/env"
  mv "$tmp/env" .env
  if $generated && $interactive; then printf '初始管理员密码（请保存） %s\n' "$password"; fi
else
  echo "沿用已有 .env 和数据卷，升级会短暂中断 VPN。"
fi
unset ADMIN_PASSWORD WG_HOST WG_PORT WG_BIND WEB_PORT MIHOMO_VERSION COMPOSE_FILE
dc() { docker compose --project-directory "$dir" --env-file "$dir/.env" -p cn-link -f "$1" "${@:2}"; }
dc "$tmp/compose.yaml" config -q
dc "$tmp/compose.yaml" pull mihomo
if ! dc "$tmp/compose.yaml" pull cn-link; then
  echo "镜像仓库不可用，改从 GitHub Release 下载相同版本。"
  download "cn-link-$arch.tar.gz"
  docker load -i "$tmp/cn-link-$arch.tar.gz"
fi
mkdir -p maintenance
if [[ -f compose.yaml ]]; then cp compose.yaml compose.previous.yaml; fi
mv "$tmp/compose.yaml" compose.yaml
mv "$tmp/updater.py" maintenance/updater.py
dc compose.yaml up -d --no-build --pull never --force-recreate
ready=false
for i in {1..45}; do
  if dc compose.yaml exec -T cn-link wget -q -T 3 -O /dev/null 'http://127.0.0.1:8080/ready?gateway=1' 2>/dev/null; then ready=true; break; fi
  sleep 2
done
$ready || die "网关未就绪，执行 cd $dir && docker compose logs --tail 30 cn-link 检查。"
if $first_install && [[ ${CN_LINK_FIREWALL:-1} == 1 ]]; then
  open_wireguard "$wg" || echo "未能完整配置主机防火墙，请手动核对 $wg/UDP。" >&2
fi
unit=/etc/systemd/system/cn-link-updater.service
if [[ -d /run/systemd/system ]] && command -v python3 >/dev/null && python3 -c 'import sys; sys.exit(sys.version_info < (3,9))'; then
  if [[ -f $unit ]] && systemctl is-active --quiet cn-link-updater; then
    systemctl restart cn-link-updater
  elif [[ ! -e $unit ]] && ask "启用网页组件更新助手？它可管理项目容器，默认不更新宿主机内核。"; then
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
web=$(dc compose.yaml port cn-link 8080)
port=$(dc compose.yaml port --protocol udp cn-link 51820)
echo "CN-Link $VERSION 已就绪。云安全组请放行 ${port##*:}/UDP，后台 $web 仅监听本机。"
echo "在自己的电脑执行 ssh -N -L 18080:$web user@你的VPS地址"
echo "浏览器打开 http://127.0.0.1:18080 ，初始密码保存在 $dir/.env。"
echo "先导入订阅并加入候选，再创建 VPN 客户端。"
