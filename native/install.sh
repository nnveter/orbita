#!/bin/sh
set -eu
cd "$(dirname "$0")"
umask 077
docker compose version >/dev/null
docker load -i bin/cluster-amd64.tar
if [ ! -e main.env ]; then
    key=$(docker run --rm local/cluster-node:1.3 key)
    test "${#key}" -ge 32
    printf 'CLUSTER_ADMIN_TOKEN=%s\n' "$key" > main.env
fi
docker compose -p orbita -f compose.yaml up -d main
tries=0
until docker compose -p orbita -f compose.yaml exec -T main cluster status >/dev/null; do
    tries=$((tries+1))
    [ "$tries" -lt 15 ] || exit 1
    sleep 1
done
echo 'Main is listening on 127.0.0.1:18080. Set up HTTPS according to README.md.'
