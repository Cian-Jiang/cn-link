#!/bin/sh
set -eu
mkdir -p /geo
cd /geo
for version in "$(date -u +%Y-%m)" "$(date -u -d "@$(($(date -u -d "$(date -u +%Y-%m)-01 00:00:00" +%s)-86400))" +%Y-%m)"; do
  if wget -q -O city.gz "https://download.db-ip.com/free/dbip-city-lite-$version.mmdb.gz" &&
     wget -q -O asn.gz "https://download.db-ip.com/free/dbip-asn-lite-$version.mmdb.gz"; then
    gzip -dc city.gz >city.mmdb
    gzip -dc asn.gz >asn.mmdb
    rm city.gz asn.gz
    echo "$version" > version
    exit 0
  fi
done
echo "Unable to obtain DB-IP Lite data" >&2
exit 1
