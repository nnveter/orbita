#!/bin/sh
# Агент Орбиты в контейнере. Сценарий содержит ключ: не передавайте его посторонним.
# Повторный запуск обновляет образ и пересоздаёт контейнер, данные сохраняются.
set -eu
umask 077
KEY=@KEY@
BASE=@BASE@
NAME=@CONTAINER@
IMAGE=@IMAGE@
fail() { printf '%s\n' "$*" >&2; exit 1; }
command -v docker >/dev/null 2>&1 || fail "Docker не найден"
ARCH=$(docker version --format '{{.Server.Arch}}' 2>/dev/null) || fail "Docker не запущен или нет прав на его использование (попробуйте sudo)"
TMP=$(mktemp -d); trap 'rm -rf "$TMP"' EXIT
echo "Загрузка агента ($ARCH) и сборка образа..."
if command -v curl >/dev/null 2>&1; then curl -fsSL -H "Authorization: Bearer $KEY" "$BASE/agent/docker-$ARCH" -o "$TMP/image.tar"
elif command -v wget >/dev/null 2>&1; then wget -q --header="Authorization: Bearer $KEY" "$BASE/agent/docker-$ARCH" -O "$TMP/image.tar"
else fail "Требуется curl или wget"; fi || fail "Не удалось загрузить агент с $BASE"
docker build -q -t "$IMAGE" - <"$TMP/image.tar" >/dev/null || fail "Образ не собран"
docker rm -f "$NAME" >/dev/null 2>&1 || true
printf 'CLUSTER_WORKER_TOKEN=%s\nORBITA_HOST_ADDRS=%s\n' "$KEY" "$({ hostname -I 2>/dev/null || ipconfig getifaddr en0 2>/dev/null || ipconfig getifaddr en1 2>/dev/null || true; } | tr '\n' ' ')" >"$TMP/env"
ID=; [ "$(uname -s)" != Darwin ] && [ ! -r /etc/machine-id ] || ID="-v /etc/machine-id:/etc/host-machine-id:ro"
start() { docker run -d --name "$NAME" --restart unless-stopped $ID --env-file "$TMP/env" @RUN@ "$@" "$IMAGE" @ARGS@ >/dev/null; }
PUBLISH=@PUBLISH@
# Main on this computer runs in a container of another name: go through the host.
if @OTHER@ && ! docker inspect orbita-main >/dev/null 2>&1; then
  PUBLISH=true
  start() { docker run -d --name "$NAME" --restart unless-stopped $ID --env-file "$TMP/env" @RUN2@ "$@" "$IMAGE" @ARGS2@ >/dev/null; }
fi
# Port 8791 serves the direct exchange; another agent may already have it.
if $PUBLISH && start -p 8791:8791 2>/dev/null; then :
else docker rm -f "$NAME" >/dev/null 2>&1 || true; start || fail "Контейнер не запущен"; fi
echo "Готово: контейнер $NAME работает и запускается вместе с Docker."
echo "Журнал: docker logs $NAME. Удаление: docker rm -f $NAME"
