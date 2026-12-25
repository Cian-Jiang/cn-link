#!/usr/bin/env bash
# CN-Link Linux installer. Release builds replace "latest" with the exact tag.
set -euo pipefail
umask 077
VERSION=latest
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
start_docker() {
  if [[ -d /run/systemd/system ]] && command -v systemctl >/dev/null 2>&1; then
    systemctl enable --now docker
  elif command -v service >/dev/null 2>&1; then
    service docker start || true
  fi
}
install_docker_official() {
  local script
  script=$(mktemp)
  trap 'rm -f -- "$script"' RETURN
  curl -fsSL https://get.docker.com -o "$script"
  if [[ -n ${DOCKER_INSTALL_MIRROR:-} ]]; then
    sh "$script" --mirror "$DOCKER_INSTALL_MIRROR"
  else
    sh "$script"
  fi
  start_docker
}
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
old_ip=''
old_web=8080
if [[ ! -e .env ]]; then
  first_install=true
  host=${WG_HOST:-}
  wg=${WG_PORT:-51820}
  password=${ADMIN_PASSWORD:-}
  if $interactive; then
    read -r -p "VPS 公网 IPv4 或域名（可留空，之后在网页填写）[$host] " input </dev/tty
    host=${input:-$host}
    read -r -p "WireGuard UDP 端口（回车用默认值）[$wg] " input </dev/tty
    wg=${input:-$wg}
  fi
  [[ $host =~ ^[a-zA-Z0-9.-]*$ ]] || die "请填写 IPv4 或域名，不带端口。"
  [[ $wg =~ ^[1-9][0-9]{0,4}$ ]] && ((wg <= 65535)) || die "UDP 端口范围为 1–65535。"
else
  echo "保留已有网关配置和数据卷，重建会短暂中断 VPN。"
  host=$(sed -n 's/^WG_HOST=//p' .env)
  old_ip=$(sed -n 's/^WEB_PUBLIC_IP=//p' .env)
  old_web=$(sed -n 's/^WEB_PORT=//p' .env)
  old_web=${old_web:-8080}
fi

web=${WEB_PORT:-$old_web}
public_ip=${WEB_PUBLIC_IP-$old_ip}
configure=$first_install
if ! $first_install; then
  if [[ -n ${WEB_PUBLIC_IP+x} || -n ${WEB_PORT+x} ]] || ask "修改后台访问方式或端口？"; then
    configure=true
  fi
fi
if $configure && $interactive; then
  if ask "允许通过公网 IPv4 访问 HTTPS 后台？使用本机生成的证书，首次需核对指纹。默认仅本机。"; then
    if [[ -z $public_ip ]] && valid_public_ip "$host"; then public_ip=$host; fi
    read -r -p "后台公网 IPv4 [$public_ip] " input </dev/tty
    public_ip=${input:-$public_ip}
    [[ -n $public_ip ]] || die "公网访问需要填写 VPS 的 IPv4 地址。"
  else
    public_ip=''
  fi
  read -r -p "后台 TCP 端口 [$web] " input </dev/tty
  web=${input:-$web}
fi
[[ $web =~ ^[1-9][0-9]{0,4}$ ]] && ((web <= 65535)) || die "后台端口范围为 1–65535。"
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
  if [[ $fw_env == 0 ]]; then echo CN_LINK_FIREWALL=0 >> "$tmp/env"; fi
else
  sed -e '/^WEB_MAPPING=/d' -e '/^WEB_PORT=/d' -e '/^WEB_PUBLIC_IP=/d' \
      -e '/^GITHUB_PROXY=/d' -e '/^DOCKER_MIRROR=/d' -e '/^GHCR_MIRROR=/d' .env > "$tmp/env"
fi
if [[ -n $github_proxy ]]; then printf 'GITHUB_PROXY=%s\n' "$github_proxy" >> "$tmp/env"; fi
if [[ -n $docker_mirror ]]; then printf 'DOCKER_MIRROR=%s\n' "$docker_mirror" >> "$tmp/env"; fi
if [[ -n $ghcr_mirror ]]; then printf 'GHCR_MIRROR=%s\n' "$ghcr_mirror" >> "$tmp/env"; fi
printf 'WEB_PORT=%s\nWEB_PUBLIC_IP=%s\n' "$web" "$public_ip" >> "$tmp/env"
if [[ -n $public_ip ]]; then
  echo 'WEB_MAPPING=0.0.0.0:${WEB_PORT}:8443' >> "$tmp/env"
fi
unset WEB_MAPPING ADMIN_PASSWORD WG_HOST WG_PORT WG_BIND WEB_PORT WEB_PUBLIC_IP MIHOMO_VERSION COMPOSE_FILE COMPOSE_PROJECT_NAME
env_file="$tmp/env"
dc() { docker compose --project-directory "$dir" --env-file "$env_file" -p cn-link -f "$1" "${@:2}"; }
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
  docker build -t cn-link-cn-link:latest "$source_dir"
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
if [[ -f compose.yaml ]]; then cp compose.yaml compose.previous.yaml; fi
if [[ -f .env ]]; then cp .env "$tmp/previous.env"; fi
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
  if ! $first_install && [[ -f $tmp/previous.env && -f compose.previous.yaml ]]; then
    if $local_rollback; then
      docker tag cn-link-cn-link:rollback cn-link-cn-link:latest || true
    fi
    mv "$tmp/previous.env" .env
    cp compose.previous.yaml compose.yaml
    dc compose.yaml up -d --no-build --pull never --force-recreate || die "未能恢复原服务，请检查 docker compose ps。"
    die "网关启动失败，已恢复原配置并重新启动，请检查端口占用。"
  fi
  if $first_install; then
    dc compose.yaml logs --tail 20 cn-link >&2 || true
    dc compose.yaml down --remove-orphans >/dev/null 2>&1 || true
    rm -f compose.yaml .env
    die "首次启动网关未就绪，已清理未完成的配置，请排查上方日志或端口占用后重试。"
  fi
  die "网关未就绪，执行 cd $dir && docker compose logs --tail 30 cn-link 检查。"
fi
mv "$tmp/updater.py" "$tmp/access.sh" maintenance/
if [[ $fw_env == 1 ]]; then
  if $first_install; then
    open_port "$wg" udp || echo "请手动核对主机防火墙 $wg/UDP。" >&2
  fi
  if [[ -n $public_ip && ( -z $old_ip || $web != "$old_web" ) ]]; then
    open_port "$web" tcp || echo "请手动核对主机防火墙 $web/TCP。" >&2
  fi
fi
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
echo "CN-Link $VERSION 已就绪。云安全组请放行 ${port##*:}/UDP。"
if [[ -n $public_ip ]]; then
  echo "云安全组另放行 $web/TCP。浏览器打开 https://$public_ip:$web"
  echo "使用本机生成的证书。首次登录前，请核对以下 SHA-256 指纹。"
  openssl x509 -in "$tls_dir/server.crt" -noout -fingerprint -sha256 -enddate
else
  echo "后台仅监听本机。请在自己的电脑执行 ssh -N -L 18080:127.0.0.1:$web user@你的VPS地址"
  echo "浏览器打开 http://127.0.0.1:18080"
fi
echo "初始密码保存在 $dir/.env。先导入订阅并加入候选，再创建 VPN 客户端。"
