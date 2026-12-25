#!/usr/bin/env bash
# Shared by the interactive installer and the local maintenance worker.
set -euo pipefail
valid_public_ip() {
  local octet
  [[ $1 =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ ]] || return 1
  local IFS=.
  for octet in $1; do
    [[ $octet == 0 || $octet != 0* ]] && ((10#$octet <= 255)) || return 1
  done
  case "$1" in
    0.*|10.*|127.*|169.254.*|172.1[6-9].*|172.2[0-9].*|172.3[01].*|192.168.*|100.6[4-9].*|100.[7-9][0-9].*|100.1[01][0-9].*|100.12[0-7].*|22[4-9].*|2[3-5][0-9].*) return 1 ;;
  esac
}
# Use only an already active firewall. Never enable one or change default policies.
open_port() {
  local port=$1 proto=$2 iface zone status
  if command -v firewall-cmd >/dev/null && firewall-cmd --state >/dev/null 2>&1; then
    iface=$(ip -4 route show default | awk '/^default/ {for(i=1;i<NF;i++) if($i=="dev"){print $(i+1);exit}}') || return 1
    [[ -n $iface ]] || return 1
    if ! zone=$(LC_ALL=C firewall-cmd --get-zone-of-interface="$iface"); then
      [[ $zone == "no zone" ]] || return 1
      zone=$(firewall-cmd --get-default-zone) || return 1
    fi
    [[ -n $zone && $zone != "no zone" ]] || return 1
    firewall-cmd --zone="$zone" --add-port="$port/$proto" || return 1
    firewall-cmd --permanent --zone="$zone" --add-port="$port/$proto" || return 1
    echo "firewalld 已在 ${zone} 区域放行 $port/${proto}。"
  elif command -v ufw >/dev/null && status=$(LC_ALL=C ufw status) && [[ $status == "Status: active"* ]]; then
    ufw allow proto "$proto" from 0.0.0.0/0 to any port "$port" || return 1
    echo "UFW 已放行 $port/${proto}。"
  else
    echo "未检测到运行中的 UFW 或 firewalld。如有其他主机防火墙，请核对 $port/${proto}。"
  fi
}

generate_cert() {
  local public_ip=$1 dest_dir=$2 tmp=$3
  valid_public_ip "$public_ip" || return 1
  command -v openssl >/dev/null || { echo "需要安装 OpenSSL" >&2; return 1; }
  mkdir -p "$dest_dir"
  openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -sha256 -nodes \
    -subj "/CN=$public_ip" -days 365 -addext "subjectAltName=IP:$public_ip" \
    -addext "basicConstraints=critical,CA:FALSE" -addext "extendedKeyUsage=serverAuth" \
    -keyout "$tmp/server.key" -out "$tmp/server.crt"
  mv "$tmp/server.key" "$tmp/server.crt" "$dest_dir/"
}

prepare_cert() {
  local public_ip=$1 tmp=$2 tls_dir
  valid_public_ip "$public_ip" || return 1
  command -v openssl >/dev/null || { echo "需要安装 OpenSSL" >&2; return 1; }
  tls_dir=".local/https/$public_ip"
  mkdir -p "$tls_dir"
  if [[ ! -s $tls_dir/server.key || ! -s $tls_dir/server.crt ]] ||
     ! openssl x509 -in "$tls_dir/server.crt" -noout -checkend 86400 >/dev/null; then
    generate_cert "$public_ip" "$tls_dir" "$tmp"
  fi
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  umask 077
  case "$1" in
    certificate)
      tmp=$(mktemp -d ./.cert.XXXXXX)
      trap 'rm -rf -- "$tmp"' EXIT
      prepare_cert "$2" "$tmp"
      openssl x509 -in ".local/https/$2/server.crt" -noout -fingerprint -sha256
      ;;
    stage)
      tmp=$(mktemp -d ./.cert.XXXXXX)
      trap 'rm -rf -- "$tmp"' EXIT
      generate_cert "$2" ".local/https/$2/staging" "$tmp"
      openssl x509 -in ".local/https/$2/staging/server.crt" -noout -fingerprint -sha256
      ;;
    renew)
      tmp=$(mktemp -d ./.cert.XXXXXX)
      trap 'rm -rf -- "$tmp"' EXIT
      generate_cert "$2" ".local/https/$2" "$tmp"
      openssl x509 -in ".local/https/$2/server.crt" -noout -fingerprint -sha256
      ;;
    open)
      [[ $2 =~ ^[1-9][0-9]{0,4}$ ]] && (( $2 <= 65535 )) || exit 1
      open_port "$2" tcp
      ;;
    *) exit 1 ;;
  esac
fi
