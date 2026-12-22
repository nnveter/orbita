#!/usr/bin/env bash
# Orbita: installation wizard for a Linux server (VPS).
#
# It first looks around without changing anything: the system, Docker and
# the projects already running in it, what listens on ports 80 and 443,
# web servers, the firewall and an earlier installation. Then it shows a
# plan. Safe steps run after one confirmation; steps that may interrupt
# running services (restarts, firewall rules, web server reloads) ask one
# by one and can be skipped or printed instead of run.
#
#   sudo ./install.sh                 the wizard
#   sudo ./install.sh --dry-run       show the plan and the commands only
#   sudo ./install.sh --uninstall     remove what the installer added
#
# Run it from the unpacked Orbita bundle (bin/cluster, bin/cluster-amd64.tar).

set -Eeuo pipefail
umask 077

BUNDLE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
ETC=/etc/orbita
DATA=/var/lib/orbita
OPT=/opt/orbita
STATE=$ETC/install.state
LOG=/var/log/orbita-install.log
IMAGE=local/cluster-node:1.6

ARGS=("$@")
DRY=0 YES=0 UNINSTALL=0 PURGE=0
MODE="" DOMAIN="" APPS="" PORT="" PROXY="" EMAIL="" CLUSTER_NAME=""
DATABASE_ENV=""

usage() {
	cat <<'EOF'
Использование: sudo ./install.sh [параметры]

  --dry-run            показать план и команды, ничего не меняя
  --yes                не спрашивать о безопасных шагах (рискованные всё равно спрашиваются)
  --mode docker|native способ установки Main (по умолчанию выбирается по системе)
  --database-env FILE  файл с ORBITA_DATABASE_URL для внешней БД PostgreSQL
  --domain NAME        адрес панели, например cluster.example.com (HTTPS)
  --apps NAME          домен для проектов, например apps.example.com
  --port N             локальный порт Main (по умолчанию первый свободный от 18080)
  --proxy caddy|nginx|none   как публиковать Main по HTTPS
  --email ADDR         адрес для Let's Encrypt (certbot)
  --name NAME          название кластера в панели
  --uninstall          удалить то, что добавил установщик (данные остаются)
  --purge              вместе с --uninstall удалить и данные
EOF
}

while [ $# -gt 0 ]; do
	case "$1" in
	--dry-run) DRY=1 ;;
	--yes | -y) YES=1 ;;
	--mode) MODE=${2:-}; shift ;;
	--database-env) DATABASE_ENV=${2:-}; shift ;;
	--domain) DOMAIN=${2:-}; shift ;;
	--apps) APPS=${2:-}; shift ;;
	--port) PORT=${2:-}; shift ;;
	--proxy) PROXY=${2:-}; shift ;;
	--email) EMAIL=${2:-}; shift ;;
	--name) CLUSTER_NAME=${2:-}; shift ;;
	--uninstall) UNINSTALL=1 ;;
	--purge) PURGE=1 ;;
	-h | --help) usage; exit 0 ;;
	*) echo "Неизвестный параметр: $1" >&2; usage; exit 2 ;;
	esac
	shift
done

# ---- Output ----
if [ -t 1 ]; then
	B=$'\e[1m' D=$'\e[2m' R=$'\e[31m' G=$'\e[32m' Y=$'\e[33m' C=$'\e[36m' N=$'\e[0m'
else
	B="" D="" R="" G="" Y="" C="" N=""
fi
title() { printf '\n%s%s%s\n' "$B" "$*" "$N"; }
info() { printf '  %s\n' "$*"; }
good() { printf '  %s✓%s %s\n' "$G" "$N" "$*"; }
warn() { printf '  %s!%s %s\n' "$Y" "$N" "$*"; }
fail() { printf '%sОшибка:%s %s\n' "$R" "$N" "$*" >&2; exit 1; }
log() { [ "$DRY" = 1 ] || printf '%s %s\n' "$(date '+%F %T')" "$*" >>"$LOG" 2>/dev/null || true; }
trap 'fail "команда на строке $LINENO завершилась ошибкой; подробности в $LOG"' ERR

INTERACTIVE=0
[ -t 0 ] && INTERACTIVE=1

# ask QUESTION [default y|n]: a yes-or-no question.
ask() {
	local q=$1 def=${2:-y} a hint
	if [ "$def" = y ]; then hint="Д/н"; else hint="д/Н"; fi
	if [ "$YES" = 1 ] && [ "$def" = y ]; then return 0; fi
	if [ "$INTERACTIVE" = 0 ]; then [ "$def" = y ]; return; fi
	read -r -p "  $q [$hint] " a || a=""
	a=${a:-$def}
	case "$a" in [yYдД]*) return 0 ;; *) return 1 ;; esac
}

# choose QUESTION DEFAULT OPTION...: one of the options, by number.
choose() {
	local q=$1 def=$2 i=1 a
	shift 2
	if [ "$INTERACTIVE" = 0 ] || [ "$YES" = 1 ]; then echo "$def"; return; fi
	printf '  %s\n' "$q" >&2
	for o in "$@"; do printf '    %d) %s%s\n' "$i" "${o#*|}" "$([ "${o%%|*}" = "$def" ] && echo '  (по умолчанию)')" >&2; i=$((i + 1)); done
	read -r -p "  Выбор: " a || a=""
	if [ -z "$a" ]; then echo "$def"; return; fi
	i=1
	for o in "$@"; do [ "$a" = "$i" ] && { echo "${o%%|*}"; return; }; i=$((i + 1)); done
	echo "$def"
}

# prompt QUESTION DEFAULT: a line of text.
prompt() {
	local a
	if [ "$INTERACTIVE" = 0 ] || [ "$YES" = 1 ]; then echo "$2"; return; fi
	read -r -p "  $1${2:+ [$2]}: " a || a=""
	echo "${a:-$2}"
}

# run CMD...: a step that changes the system; printed in a dry run.
run() {
	if [ "$DRY" = 1 ]; then printf '    %s$ %s%s\n' "$D" "$*" "$N"; return 0; fi
	log "run: $*"
	"$@" >>"$LOG" 2>&1
}

# risky LABEL CMD...: a step that may interrupt running services. The
# administrator runs it, skips it or takes the commands to run later.
# showcmd prints a command as it would be typed.
showcmd() {
	if [ "$1" = sh ] && [ "$2" = -c ]; then printf '%s' "$3"; else printf '%q ' "$@"; fi
}
SKIPPED=()
risky() {
	local label=$1 a
	shift
	if [ "$DRY" = 1 ]; then
		printf '  %s[риск]%s %s\n    %s$ %s%s\n' "$Y" "$N" "$label" "$D" "$(showcmd "$@")" "$N"
		return 0
	fi
	if [ "$INTERACTIVE" = 0 ]; then
		warn "Пропущено без подтверждения: $label"
		SKIPPED+=("$label: $(showcmd "$@")")
		return 1
	fi
	printf '\n  %s[риск]%s %s\n    $ %s\n' "$Y" "$N" "$label" "$(showcmd "$@")"
	read -r -p "  Выполнить? [в]ыполнить / [п]ропустить / [к]оманды на потом (по умолчанию: п) " a || a=""
	case "$a" in
	[вВyY]*)
		log "risky: $*"
		if "$@" >>"$LOG" 2>&1; then
			good "Выполнено"
		else
			warn "Команда завершилась ошибкой; подробности в $LOG"
			SKIPPED+=("$label (ошибка): $(showcmd "$@")")
			return 1
		fi
		;;
	[кКcC]*) SKIPPED+=("$label: $(showcmd "$@")"); info "Команда сохранена в итоговом списке"; return 1 ;;
	*) SKIPPED+=("$label: $(showcmd "$@")"); info "Пропущено"; return 1 ;;
	esac
}

# A skipped or failed restart leaves the old HTTP server reachable.
# Stop the upgrade here instead of changing its settings or its agent.
restart_main() {
	local label="Перезапустить Main с новой версией"
	if [ "$MODE" = docker ] && [ "$AGENT" = yes ]; then
		label+=" и переподключить локальный агент с прежним томом"
	fi
	if ! risky "$label (короткий перерыв в работе)" "$@"; then
		printf '  %s\n' "${SKIPPED[@]}"
		fail "обновление не завершено. Проверьте журнал и повторите установку в терминале с подтверждением перезапуска"
	fi
}

# remember KEY VALUE: the installation state, for updates and removal.
remember() {
	[ "$DRY" = 1 ] && return 0
	mkdir -p "$ETC"
	touch "$STATE"
	grep -v "^$1=" "$STATE" >"$STATE.tmp" || true
	printf '%s=%s\n' "$1" "$2" >>"$STATE.tmp"
	mv "$STATE.tmp" "$STATE"
}
recall() { [ -f "$STATE" ] && sed -n "s/^$1=//p" "$STATE" | tail -1 || true; }
created() { remember "FILE_$(printf '%s' "$1" | md5sum | cut -c1-8)" "$1"; }

# ---- Root ----
if [ "$(id -u)" != 0 ]; then
	if command -v sudo >/dev/null && [ "$DRY" = 0 ]; then
		echo "Нужны права администратора; перезапуск через sudo…"
		exec sudo -E bash "$0" "${ARGS[@]}"
	fi
	[ "$DRY" = 1 ] || fail "запустите от root или через sudo"
	warn "Пробный запуск без прав root: часть сведений может быть недоступна"
fi
[ "$DRY" = 1 ] || { mkdir -p "$(dirname "$LOG")"; touch "$LOG"; chmod 600 "$LOG"; }
log "install.sh ${ARGS[*]}"

# ---- Removal ----
if [ "$UNINSTALL" = 1 ]; then
	title "Удаление Орбиты"
	mode=$(recall MODE)
	[ -n "$mode" ] || warn "Сведения об установке не найдены в $STATE; удаляется то, что найдено"
	info "Будут остановлены и удалены Main, агент и Caddy, добавленные установщиком."
	[ "$PURGE" = 1 ] && warn "Данные кластера (задачи, файлы на Main, ключи) будут удалены безвозвратно" || info "Данные остаются в $DATA и в томах Docker."
	ask "Продолжить?" n || exit 0
	if command -v docker >/dev/null && [ -f "$OPT/compose.yaml" ]; then
		risky "Остановить контейнеры Орбиты" docker compose -p orbita -f "$OPT/compose.yaml" down $([ "$PURGE" = 1 ] && echo -v) || true
	fi
	for unit in orbita-main orbita-agent; do
		if [ -f "/etc/systemd/system/$unit.service" ]; then
			risky "Остановить службу $unit" systemctl disable --now "$unit" || true
			run rm -f "/etc/systemd/system/$unit.service"
		fi
	done
	command -v systemctl >/dev/null && run systemctl daemon-reload || true
	if [ -f "$STATE" ]; then
		while IFS='=' read -r k v; do
			# Links go too, also when their target went first.
			case "$k" in FILE_*) if [ -e "$v" ] || [ -L "$v" ]; then run rm -f "$v"; fi ;; esac
		done <"$STATE"
		if [ -n "$(recall NGINX_SITE)" ]; then
			risky "Перезагрузить nginx без конфигурации Орбиты" sh -c 'nginx -t && systemctl reload nginx' || true
		fi
		if [ -n "$(recall CADDY_IMPORT)" ]; then
			run sed -i '\#import /etc/caddy/orbita.caddy#d' /etc/caddy/Caddyfile
			risky "Перезагрузить Caddy без конфигурации Орбиты" systemctl reload caddy || true
		fi
	fi
	run rm -f /usr/local/bin/orbita
	if [ "$PURGE" = 1 ]; then run rm -rf "$DATA" "$ETC" "$OPT"; else run rm -f "$STATE"; fi
	good "Готово"
	[ ${#SKIPPED[@]} -gt 0 ] && { title "Пропущенные шаги"; printf '  %s\n' "${SKIPPED[@]}"; }
	exit 0
fi

# ---- 1. What is here: nothing changes ----
title "1. Проверка сервера (ничего не меняется)"

. /etc/os-release 2>/dev/null || true
OS_NAME=${PRETTY_NAME:-неизвестная система}
ARCH=$(uname -m)
CPUS=$(nproc 2>/dev/null || echo ?)
MEM=$(awk '/MemTotal/ {printf "%.1f", $2/1048576}' /proc/meminfo 2>/dev/null || echo ?)
DISK=$(df -BG --output=avail / 2>/dev/null | tail -1 | tr -dc 0-9 || echo ?)
info "Система: $OS_NAME, $ARCH, CPU $CPUS, память $MEM ГиБ, свободно на диске $DISK ГиБ"
[ "$ARCH" = x86_64 ] || fail "комплект собран для x86_64 (amd64), а этот сервер — $ARCH"
[ -x "$BUNDLE/bin/cluster" ] || [ -f "$BUNDLE/bin/cluster-amd64.tar" ] || fail "запустите установщик из распакованного комплекта: рядом нет bin/cluster"
[ "${DISK:-0}" != "?" ] && [ "$DISK" -lt 2 ] && warn "На диске меньше 2 ГиБ: Main нужно место для состояния и временных файлов"

HAS_SYSTEMD=0
[ -d /run/systemd/system ] && HAS_SYSTEMD=1

HAS_DOCKER=0 DOCKER_OK=0 HAS_COMPOSE=0
if command -v docker >/dev/null; then
	HAS_DOCKER=1
	if docker info >/dev/null 2>&1; then DOCKER_OK=1; fi
	if docker compose version >/dev/null 2>&1; then HAS_COMPOSE=1; fi
fi
CONTAINERS=()
if [ "$DOCKER_OK" = 1 ]; then
	mapfile -t CONTAINERS < <(docker ps --format '{{.Names}}|{{.Image}}|{{.Ports}}' 2>/dev/null)
	projects=$(docker ps --format '{{.Label "com.docker.compose.project"}}' 2>/dev/null | sort -u | grep -v '^$' | grep -v '^orbita$' | paste -sd, - || true)
	good "Docker работает: контейнеров ${#CONTAINERS[@]}${projects:+, проекты compose: $projects}"
	[ "$HAS_COMPOSE" = 1 ] || warn "Нет docker compose (плагин compose v2)"
elif [ "$HAS_DOCKER" = 1 ]; then
	warn "Docker установлен, но не отвечает (служба остановлена или нет прав)"
else
	info "Docker не установлен"
fi

# Who listens on a port: a process name or "-".
port_owner() {
	local p=$1 line
	line=$(ss -ltnpH "( sport = :$p )" 2>/dev/null | head -1 || true)
	[ -z "$line" ] && { echo "-"; return; }
	echo "$line" | grep -o 'users:(("[^"]*"' | head -1 | sed -e 's/users:(("//' -e 's/"$//' || echo "занят"
}
# The container that publishes a port, if any.
port_container() {
	local p=$1 c
	for c in "${CONTAINERS[@]}"; do
		case "${c##*|}" in *":$p->"*) echo "${c%%|*}"; return ;; esac
	done
}
P80=$(port_owner 80)
P443=$(port_owner 443)
for p in 80 443; do
	o=$([ "$p" = 80 ] && echo "$P80" || echo "$P443")
	c=$(port_container "$p")
	if [ "$o" = "-" ]; then info "Порт $p свободен"; else info "Порт $p занят: $o${c:+ (контейнер $c)}"; fi
done

WEB=""
for s in nginx caddy apache2 httpd; do
	if [ "$HAS_SYSTEMD" = 1 ] && systemctl is-active --quiet "$s" 2>/dev/null; then WEB=$s; break; fi
done
TRAEFIK=""
for c in "${CONTAINERS[@]}"; do
	case "$c" in *traefik* | *nginx-proxy* | *caddy* | *nginx*) TRAEFIK=${c%%|*}; break ;; esac
done
[ -n "$WEB" ] && info "Веб-сервер: $WEB (служба)"
[ -n "$TRAEFIK" ] && [ -z "$WEB" ] && info "Обратный прокси в контейнере: $TRAEFIK"

FW="нет" FW_KIND=""
if command -v ufw >/dev/null && ufw status 2>/dev/null | grep -q "Status: active"; then
	FW="ufw (включён)" FW_KIND=ufw
elif command -v firewall-cmd >/dev/null && firewall-cmd --state >/dev/null 2>&1; then
	FW="firewalld (включён)" FW_KIND=firewalld
elif command -v nft >/dev/null && nft list ruleset 2>/dev/null | grep -q 'hook input.*policy drop'; then
	FW="nftables с запретом по умолчанию" FW_KIND=custom
elif command -v iptables >/dev/null && iptables -S INPUT 2>/dev/null | grep -q '^-P INPUT DROP'; then
	FW="iptables с запретом по умолчанию" FW_KIND=custom
fi
info "Файрвол: $FW"
[ "$FW_KIND" = ufw ] && [ "$DOCKER_OK" = 1 ] && info "Docker публикует порты в обход ufw; Main будет слушать только 127.0.0.1, это безопасно"

EXISTING=""
if [ -f "$STATE" ]; then EXISTING=$(recall MODE); fi
if [ -z "$EXISTING" ] && [ "$DOCKER_OK" = 1 ] && docker ps -a --format '{{.Names}}' | grep -qx orbita-main; then EXISTING=docker; fi
if [ -z "$EXISTING" ] && [ -f /etc/systemd/system/orbita-main.service ]; then EXISTING=native; fi
[ -n "$EXISTING" ] && warn "Орбита уже установлена ($EXISTING): будет обновление, ключи и данные сохраняются"

# ---- 2. Questions ----
title "2. Параметры установки"

if [ -z "$MODE" ]; then
	MODE=$EXISTING
	if [ -z "$MODE" ]; then
		if [ "$DOCKER_OK" = 1 ] && [ "$HAS_COMPOSE" = 1 ]; then def=docker; else def=native; fi
		opts=("native|Служба systemd (программа на сервере)")
		[ "$DOCKER_OK" = 1 ] && [ "$HAS_COMPOSE" = 1 ] && opts=("docker|Контейнер Docker (не затрагивает другие контейнеры)" "${opts[@]}")
		MODE=$(choose "Как запускать Main?" "$def" "${opts[@]}")
	fi
fi
if [ -n "$EXISTING" ] && [ "$MODE" != "$EXISTING" ]; then
	fail "установлен режим $EXISTING. Смена режима требует отдельного переноса данных"
fi
case "$MODE" in
docker) [ "$DOCKER_OK" = 1 ] && [ "$HAS_COMPOSE" = 1 ] || fail "для установки в Docker нужен работающий Docker с compose" ;;
native) [ "$HAS_SYSTEMD" = 1 ] || fail "для установки службой нужен systemd; выберите --mode docker" ;;
*) fail "--mode: docker или native" ;;
esac
good "Способ: $MODE"
if [ ! -s "$ETC/main.env" ]; then
	if [ -n "$EXISTING" ] || [ -f "$DATA/jobs.json" ] || [ -f "$DATA/jobs.json.postgres" ] ||
		{ [ "$MODE" = docker ] && docker volume inspect orbita_queue >/dev/null 2>&1; }; then
		fail "восстановите $ETC/main.env от прежней установки. Нельзя менять ключ администратора при обновлении"
	fi
elif ! grep -Eq '^CLUSTER_ADMIN_TOKEN=.{32,}$' "$ETC/main.env"; then
	fail "проверьте CLUSTER_ADMIN_TOKEN в $ETC/main.env"
fi

# Keep credentials out of argv, logs and the installation state. Never
# replace the password of an existing volume, even after an uninstall.
DATABASE=json
if [ -f "$ETC/postgres.env" ]; then
	[ "$MODE" = docker ] && [ -z "$DATABASE_ENV" ] || fail "уже настроен PostgreSQL в Docker. Перенос базы выполняется отдельно"
	DATABASE=managed
elif [ "$(recall DATABASE)" = managed ] || {
	[ -f "$ETC/database.env" ] &&
		grep -q '^ORBITA_DATABASE_URL=postgresql://orbita:[A-Za-z0-9]*@postgres:5432/orbita?sslmode=disable$' "$ETC/database.env"
}; then
	fail "восстановите $ETC/postgres.env из резервной копии"
elif [ -n "$DATABASE_ENV" ]; then
	[ -f "$DATABASE_ENV" ] && [ "$(grep -c . "$DATABASE_ENV")" = 1 ] && grep -q '^ORBITA_DATABASE_URL=postgres\(ql\)\?://.' "$DATABASE_ENV" ||
		fail "укажите файл с одной строкой ORBITA_DATABASE_URL=postgresql://…"
	if [ -f "$ETC/database.env" ]; then
		cmp -s "$DATABASE_ENV" "$ETC/database.env" || fail "файл $ETC/database.env уже есть и отличается. Для обновления программы уберите --database-env"
		DATABASE_ENV=""
	fi
	DATABASE=external
elif [ -f "$ETC/database.env" ]; then
	grep -q '^ORBITA_DATABASE_URL=.' "$ETC/database.env" || fail "проверьте $ETC/database.env"
	DATABASE=external
elif [ -f "$ETC/main.env" ] && grep -q '^ORBITA_DATABASE_URL=.' "$ETC/main.env"; then
	DATABASE=main-env
elif [ "$(recall DATABASE)" = external ] || [ "$(recall DATABASE)" = main-env ]; then
	fail "отсутствуют настройки прежней базы PostgreSQL. Восстановите файлы в $ETC"
elif [ "$MODE" = docker ]; then
	DATABASE=managed
fi
if [ "$DATABASE" = managed ]; then
	[ -f "$BUNDLE/postgres-init.sql" ] && [ -f "$BUNDLE/compose.yaml" ] || fail "проверьте наличие postgres-init.sql и compose.yaml в комплекте"
	if [ ! -f "$ETC/postgres.env" ]; then
		volumes=$(docker volume ls --format '{{.Name}}') || fail "не удалось проверить тома PostgreSQL"
		if grep -Fxq orbita_pgdata <<<"$volumes"; then
			fail "найден том orbita_pgdata. Восстановите $ETC/postgres.env от этой установки"
		fi
	fi
fi

# The local port of Main: the previous one or the first free from 18080.
if [ -z "$PORT" ]; then
	PORT=$(recall PORT)
	if [ -z "$PORT" ]; then
		PORT=18080
		while [ "$(port_owner "$PORT")" != "-" ]; do PORT=$((PORT + 1)); done
	fi
fi
[[ "$PORT" =~ ^[1-9][0-9]{0,4}$ ]] && [ "$PORT" -le 65535 ] || fail "--port: укажите порт от 1 до 65535"
good "Main будет слушать 127.0.0.1:$PORT (снаружи недоступен напрямую)"

[ -n "$DOMAIN" ] || DOMAIN=$(recall DOMAIN)
if [ -z "$DOMAIN" ]; then
	info "Адрес панели нужен, чтобы открывать её по HTTPS и подключать устройства с других компьютеров."
	DOMAIN=$(prompt "Адрес панели (например cluster.example.com; пусто — только через SSH-туннель)" "")
fi
DOMAIN=${DOMAIN,,}
if [ -n "$DOMAIN" ]; then
	ips=$(getent ahostsv4 "$DOMAIN" 2>/dev/null | awk '{print $1}' | sort -u | paste -sd' ' - || true)
	mine=$(ip -4 -o addr show scope global 2>/dev/null | awk '{print $4}' | cut -d/ -f1 | paste -sd' ' - || true)
	if [ -z "$ips" ]; then
		warn "$DOMAIN пока не указывает ни на какой адрес: создайте DNS-запись A на этот сервер ($mine), иначе сертификат не выпустится"
	elif ! printf '%s\n' $mine | grep -qxF -f <(printf '%s\n' $ips); then
		warn "$DOMAIN указывает на $ips, а у сервера адреса $mine (за NAT это нормально)"
	else
		good "$DOMAIN указывает на этот сервер"
	fi
	[ -n "$APPS" ] || APPS=$(recall APPS)
	[ -n "$APPS" ] || APPS=$(prompt "Домен для проектов хостинга (например apps.example.com; пусто — не нужно)" "")
	APPS=${APPS,,}
	[ -n "$CLUSTER_NAME" ] || [ -n "$(recall MODE)" ] || CLUSTER_NAME=$(prompt "Название кластера (пусто — «Орбита»)" "")
fi

# How Main reaches the internet over HTTPS.
if [ -z "$PROXY" ]; then
	PROXY=$(recall PROXY)
	if [ -z "$PROXY" ] && [ -n "$DOMAIN" ]; then
		if [ "$P80" = "-" ] && [ "$P443" = "-" ]; then
			PROXY=$(choose "Порты 80 и 443 свободны. Как выпускать HTTPS?" caddy "caddy|Установить Caddy: сертификаты Let's Encrypt автоматически" "none|Не публиковать, настрою сам")
		elif [ "$WEB" = nginx ]; then
			PROXY=$(choose "Порты заняты nginx. Добавить Орбиту в nginx отдельным файлом?" nginx "nginx|Да: отдельный файл, проверка nginx -t, перезагрузка по подтверждению" "none|Нет, настрою сам")
		elif [ "$WEB" = caddy ]; then
			PROXY=$(choose "Порты заняты Caddy. Добавить Орбиту в Caddy отдельным файлом?" caddy-existing "caddy-existing|Да: отдельный файл и строка import, проверка и перезагрузка по подтверждению" "none|Нет, настрою сам")
		else
			info "Порты 80/443 заняты ($P80/$P443${TRAEFIK:+, $TRAEFIK}): существующий прокси не изменяется."
			PROXY=none
		fi
	fi
fi
[ -n "$PROXY" ] || PROXY=none
good "HTTPS: $(case "$PROXY" in caddy) echo "Caddy (новый)" ;; caddy-existing) echo "существующий Caddy" ;; nginx) echo "nginx" ;; *) echo "не настраивается" ;; esac)"

AGENT=$(recall AGENT)
if [ -z "$AGENT" ] && [ -f "$ETC/agent.env" ]; then AGENT=yes; fi
if [ -z "$AGENT" ]; then
	if ask "Запустить на этом сервере ещё и агент (сервер будет выполнять задачи и хранить данные)?" n; then AGENT=yes; else AGENT=no; fi
fi

# Only manage a container created by this wizard. Keep the original
# device name if the host was renamed since installation.
agent_name=$(recall AGENT_NAME)
old_agent=""
if [ "$MODE" = docker ] && [ "$AGENT" = yes ]; then
	old_agent=$(docker ps -aq --no-trunc --filter 'name=^/orbita-agent$')
	if [ -n "$old_agent" ]; then
		grep -q '^CLUSTER_WORKER_TOKEN=.' "$ETC/agent.env" 2>/dev/null || fail "восстановите ключ устройства в $ETC/agent.env"
		volume=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/data"}}{{.Name}}{{end}}{{end}}' "$old_agent")
		[ "$volume" = orbita-agent-data ] || fail "у orbita-agent нестандартный том. Обновите этот агент вручную"
		agent_name=$(docker inspect -f '{{range .Config.Cmd}}{{println .}}{{end}}' "$old_agent" | awk 'prev == "-name" {print; exit} {prev=$0}')
		[ -n "$agent_name" ] || fail "не удалось определить имя существующего агента"
	fi
fi
if [ -z "$agent_name" ]; then agent_name=$(hostname -s 2>/dev/null || echo server); fi

# ---- 3. The plan ----
title "3. План"
info "Будет сделано:"
info "  • каталоги $ETC (ключи, доступ только root), $DATA (данные), $OPT (агенты для подключения устройств)"
[ -f "$ETC/main.env" ] && info "  • ключ администратора уже есть и не меняется" || info "  • создан ключ администратора в $ETC/main.env"
case "$DATABASE" in
managed) info "  • PostgreSQL 17 в Docker, том orbita_pgdata, порт БД не публикуется" ;;
external|main-env) info "  • подключение к указанной базе PostgreSQL" ;;
json) warn "Для systemd без --database-env сохраняется режим jobs.json" ;;
esac
if [ "$DATABASE" != json ]; then
	info "  • при первом запуске с пустой базой Main перенесёт существующее состояние из jobs.json, оставив файл на месте"
fi
if [ "$MODE" = docker ]; then
	info "  • загружен образ $IMAGE; проект compose «orbita» с контейнером orbita-main (127.0.0.1:$PORT)"
else
	info "  • программа /usr/local/bin/orbita, пользователь orbita, служба orbita-main.service (127.0.0.1:$PORT)"
fi
case "$PROXY" in
caddy) info "  • Caddy на портах 80/443 для $DOMAIN${APPS:+ и *.$APPS}" ;;
caddy-existing) info "  • файл /etc/caddy/orbita.caddy и строка import в /etc/caddy/Caddyfile" ;;
nginx) info "  • файл конфигурации nginx для $DOMAIN; сертификат через certbot, если он установлен" ;;
esac
[ "$AGENT" = yes ] && info "  • агент на этом сервере"
info "Не будет затронуто: другие контейнеры и проекты compose, существующие сайты, правила файрвола без вашего подтверждения, SSH."
[ "$DRY" = 1 ] && { title "Команды (пробный запуск)"; }
[ "$DRY" = 1 ] || ask "Начать установку?" y || exit 0

# ---- 4. Installation ----
title "4. Установка"
remember MODE "$MODE"
remember PORT "$PORT"
remember DOMAIN "$DOMAIN"
remember APPS "$APPS"
remember PROXY "$PROXY"
remember AGENT "$AGENT"

run mkdir -p "$ETC" "$DATA" "$OPT"
run chmod 700 "$ETC"
run install -m 755 "$BUNDLE/bin/cluster" "$OPT/cluster"
for f in cluster.exe cluster-linux-arm64 cluster-darwin-arm64 cluster-darwin-amd64 cluster-android-arm64; do
	[ -f "$BUNDLE/bin/$f" ] && run install -m 644 "$BUNDLE/bin/$f" "$OPT/$f"
done

if [ ! -f "$ETC/main.env" ]; then
	if [ "$DRY" = 1 ]; then
		printf '    %s$ (создать ключ администратора в %s)%s\n' "$D" "$ETC/main.env" "$N"
	else
		key=$("$BUNDLE/bin/cluster" key)
		[ "${#key}" -ge 32 ] || fail "не удалось создать ключ"
		printf 'CLUSTER_ADMIN_TOKEN=%s\n' "$key" >"$ETC/main.env"
		chmod 600 "$ETC/main.env"
		good "Ключ администратора создан"
	fi
fi
if [ "$DRY" = 0 ]; then
	grep -v '^ORBITA_HOSTING_DOMAIN=' "$ETC/main.env" >"$ETC/main.env.tmp" || true
	[ -n "$APPS" ] && printf 'ORBITA_HOSTING_DOMAIN=%s\n' "$APPS" >>"$ETC/main.env.tmp"
	mv "$ETC/main.env.tmp" "$ETC/main.env"
	chmod 600 "$ETC/main.env"
fi

database_file=""
case "$DATABASE" in
managed)
	run install -m 644 "$BUNDLE/postgres-init.sql" "$OPT/postgres-init.sql"
	if [ "$DRY" = 0 ]; then
		if [ ! -f "$ETC/postgres.env" ]; then
			admin_password=$("$BUNDLE/bin/cluster" key)
			app_password=$("$BUNDLE/bin/cluster" key)
			[ "${#admin_password}" -ge 32 ] && [ "${#app_password}" -ge 32 ] || fail "не удалось создать пароли PostgreSQL"
			printf 'POSTGRES_PASSWORD=%s\nORBITA_PG_PASSWORD=%s\n' "$admin_password" "$app_password" >"$ETC/postgres.env"
		fi
		app_password=$(sed -n 's/^ORBITA_PG_PASSWORD=//p' "$ETC/postgres.env")
		[[ $app_password =~ ^[A-Za-z0-9]{32,}$ ]] || fail "проверьте $ETC/postgres.env"
		dsn="ORBITA_DATABASE_URL=postgresql://orbita:$app_password@postgres:5432/orbita?sslmode=disable"
		if [ ! -f "$ETC/database.env" ]; then
			printf '%s\n' "$dsn" >"$ETC/database.env"
		elif [ "$(cat "$ETC/database.env")" != "$dsn" ]; then
			fail "файлы postgres.env и database.env должны относиться к одной установке"
		fi
		chmod 600 "$ETC/postgres.env" "$ETC/database.env"
	fi
	;;
external)
	[ -z "$DATABASE_ENV" ] || run install -m 600 "$DATABASE_ENV" "$ETC/database.env"
	database_file=$ETC/database.env
	;;
esac
remember DATABASE "$DATABASE"

if [ "$MODE" = docker ]; then
	run docker load -i "$BUNDLE/bin/cluster-amd64.tar"
	compose=$OPT/compose.yaml
	caddy_service=""
	if [ "$PROXY" = caddy ]; then
		caddy_service=$(
			cat <<EOF
  caddy:
    image: caddy:2-alpine
    container_name: orbita-caddy
    restart: unless-stopped
    network_mode: host
    volumes:
      - $ETC/Caddyfile:/etc/caddy/Caddyfile:ro
      - caddy_data:/data
      - caddy_config:/config
EOF
		)
	fi
	if [ "$DRY" = 1 ]; then
		printf '    %s$ (записать %s)%s\n' "$D" "$compose" "$N"
	else
		{
			cat <<EOF
# Written by install.sh; the project "orbita" holds only Orbita's containers.
services:
$caddy_service
EOF
			if [ "$DATABASE" = managed ]; then
				# Share the database service, health check, mounts and networks
				# with the local launch. Keep the existing "orbita_queue" volume.
				sed -e '/^services:$/d' -e '/^volumes:$/,$d' \
					-e "s|127.0.0.1:18080:|127.0.0.1:$PORT:|" \
					-e "s|\[postgres.env\]|[$ETC/postgres.env]|" \
					-e "s|\[main.env, database.env\]|[$ETC/main.env, $ETC/database.env]|" "$BUNDLE/compose.yaml"
			else
				cat <<EOF
  main:
    image: $IMAGE
    container_name: orbita-main
    pull_policy: never
    restart: unless-stopped
    command: ["main", "-listen", ":8080"]
    ports:
      - "127.0.0.1:$PORT:8080"
    env_file: [$ETC/main.env${database_file:+, $database_file}]
    environment:
      ORBITA_TRUSTED_PROXIES: gateway
    volumes: [queue:/data]
    cpu_shares: 4096
    oom_score_adj: -500
    cap_drop: [ALL]
    security_opt: ["no-new-privileges:true"]
EOF
			fi
			echo "volumes:"
			if [ -n "$caddy_service" ]; then printf '  caddy_data: {}\n  caddy_config: {}\n'; fi
			if [ "$DATABASE" = managed ]; then
				sed '1,/^volumes:$/d' "$BUNDLE/compose.yaml"
			else
				echo "  queue: {}"
			fi
		} >"$compose"
		docker compose -p orbita -f "$compose" config --quiet || fail "проверьте конфигурацию Compose"
		created "$compose"
	fi
	if docker ps --format '{{.Names}}' 2>/dev/null | grep -qx orbita-main || [ -n "$old_agent" ]; then
		restart_main docker compose -p orbita -f "$compose" up -d main
	else
		run docker compose -p orbita -f "$compose" up -d main
	fi
else
	if ! id orbita >/dev/null 2>&1; then
		run useradd --system --home-dir "$DATA" --shell /usr/sbin/nologin orbita
	fi
	run chown orbita:orbita "$DATA"
	# Directories created under umask 077 otherwise hide the agent
	# downloads from the unprivileged Main, including on 1.4 upgrades.
	run chgrp orbita "$OPT"
	run chmod 750 "$OPT"
	unit=/etc/systemd/system/orbita-main.service
	if [ "$DRY" = 1 ]; then
		printf '    %s$ (записать %s)%s\n' "$D" "$unit" "$N"
	else
		cat >"$unit.new" <<EOF
[Unit]
Description=Orbita Main
After=network-online.target
Wants=network-online.target

[Service]
User=orbita
EnvironmentFile=$ETC/main.env
${database_file:+EnvironmentFile=$database_file}
Environment=ORBITA_AGENT_DIR=$OPT
WorkingDirectory=$DATA
ExecStart=/usr/local/bin/orbita main -listen 127.0.0.1:$PORT -state $DATA/jobs.json
Restart=always
RestartSec=3
# Heavy tasks on this server must not starve Main.
CPUWeight=1000
OOMScoreAdjust=-500
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
ReadWritePaths=$DATA

[Install]
WantedBy=multi-user.target
EOF
	fi
	upgrading=0
	[ -f /usr/local/bin/orbita ] && systemctl is-active --quiet orbita-main 2>/dev/null && upgrading=1
	if [ "$upgrading" = 1 ]; then
		run install -m 755 "$BUNDLE/bin/cluster" /usr/local/bin/orbita.new
		[ "$DRY" = 1 ] || mv "$unit.new" "$unit"
		run systemctl daemon-reload
		restart_main sh -c 'mv /usr/local/bin/orbita.new /usr/local/bin/orbita && systemctl restart orbita-main'
	else
		run install -m 755 "$BUNDLE/bin/cluster" /usr/local/bin/orbita
		[ "$DRY" = 1 ] || { mv "$unit.new" "$unit"; created "$unit"; }
		run systemctl daemon-reload
		run systemctl enable --now orbita-main
	fi
fi

# Main answers on its port.
if [ "$DRY" = 0 ]; then
	tries=0
	until health=$(curl --max-time 3 -fsS "http://127.0.0.1:$PORT/healthz" 2>/dev/null); do
		tries=$((tries + 1))
		[ "$tries" -lt 300 ] || fail "Main не отвечает на 127.0.0.1:$PORT. Проверьте ход миграции: $([ "$MODE" = docker ] && echo "docker logs orbita-main" || echo "journalctl -u orbita-main")"
		sleep 1
	done
	backend=PostgreSQL
	[ "$DATABASE" = json ] && backend=JSON
	[[ "$health" == *"\"Version\":\"${IMAGE##*:}\""* && "$health" == *"\"Database\":\"$backend\""* ]] ||
		fail "на порту $PORT запущена другая версия Main или выбран другой тип базы данных"
	good "Main ${IMAGE##*:} работает на 127.0.0.1:$PORT ($backend)"
fi

# ---- 5. HTTPS ----
caddy_site() {
	cat <<EOF
$DOMAIN {
	encode gzip
	reverse_proxy 127.0.0.1:$PORT
}
EOF
	if [ -n "$APPS" ]; then
		cat <<EOF

# Projects at NAME.$APPS and users' own domains: certificates are issued
# for names Main confirms.
https:// {
	tls {
		on_demand
	}
	reverse_proxy 127.0.0.1:$PORT
}
EOF
	fi
}
case "$PROXY" in
caddy)
	title "5. HTTPS через Caddy"
	if [ "$DRY" = 1 ]; then printf '    %s$ (записать Caddyfile)%s\n' "$D" "$N"; fi
	conf=$ETC/Caddyfile
	[ "$MODE" = native ] && conf=/etc/caddy/Caddyfile
	if [ "$MODE" = native ] && ! command -v caddy >/dev/null; then
		if command -v apt-get >/dev/null && apt-cache show caddy >/dev/null 2>&1; then
			risky "Установить пакет caddy из репозитория системы" apt-get install -y caddy || PROXY=none
		elif command -v dnf >/dev/null; then
			risky "Установить пакет caddy (dnf)" dnf install -y caddy || PROXY=none
		else
			warn "Пакет caddy недоступен в репозиториях этой системы; установите Caddy вручную или выберите --mode docker"
			PROXY=none
		fi
	fi
	if [ "$PROXY" = caddy ] && [ "$DRY" = 0 ]; then
		{
			[ -n "$APPS" ] && printf '{\n\ton_demand_tls {\n\t\task http://127.0.0.1:%s/hosting/ask\n\t}\n}\n\n' "$PORT"
			caddy_site
		} >"$conf.orbita"
		if [ "$MODE" = native ] && [ -s "$conf" ] && ! grep -q "Written by install.sh" "$conf" && ! grep -q '^:80' "$conf"; then
			warn "$conf уже содержит сайты; Орбита добавляется отдельным файлом"
			mv "$conf.orbita" /etc/caddy/orbita.caddy
			created /etc/caddy/orbita.caddy
			grep -q 'import /etc/caddy/orbita.caddy' "$conf" || { printf '\nimport /etc/caddy/orbita.caddy\n' >>"$conf"; remember CADDY_IMPORT yes; }
		else
			{ echo "# Written by install.sh"; cat "$conf.orbita"; } >"$conf"
			rm -f "$conf.orbita"
			[ "$MODE" = docker ] && created "$conf"
		fi
		chmod 644 "$conf"
		if [ "$MODE" = docker ]; then
			run docker compose -p orbita -f "$OPT/compose.yaml" up -d caddy
		else
			caddy validate --config "$conf" >>"$LOG" 2>&1 || fail "Caddy отклонил конфигурацию; подробности в $LOG"
			risky "Перезагрузить Caddy с новой конфигурацией" systemctl reload-or-restart caddy || true
		fi
		good "Caddy выпустит сертификат для $DOMAIN при первом обращении"
	fi
	;;
caddy-existing)
	title "5. HTTPS через существующий Caddy"
	if [ "$DRY" = 1 ]; then
		printf '    %s$ (записать /etc/caddy/orbita.caddy, добавить import, проверить caddy validate)%s\n' "$D" "$N"
		risky "Перезагрузить Caddy (действующие сайты продолжат работать)" systemctl reload caddy
	else
		caddy_site >/etc/caddy/orbita.caddy
		chmod 644 /etc/caddy/orbita.caddy
		created /etc/caddy/orbita.caddy
		cp /etc/caddy/Caddyfile "$ETC/Caddyfile.before-orbita"
		grep -q 'import /etc/caddy/orbita.caddy' /etc/caddy/Caddyfile || { printf '\nimport /etc/caddy/orbita.caddy\n' >>/etc/caddy/Caddyfile; remember CADDY_IMPORT yes; }
		if caddy validate --config /etc/caddy/Caddyfile >>"$LOG" 2>&1; then
			risky "Перезагрузить Caddy (действующие сайты продолжат работать)" systemctl reload caddy || true
		else
			cp "$ETC/Caddyfile.before-orbita" /etc/caddy/Caddyfile
			warn "Caddy отклонил конфигурацию; прежний Caddyfile восстановлен. Подробности в $LOG"
		fi
		[ -n "$APPS" ] && warn "Для проектов на *.$APPS добавьте в глобальные параметры Caddy: on_demand_tls { ask http://127.0.0.1:$PORT/hosting/ask }"
	fi
	;;
nginx)
	title "5. HTTPS через nginx"
	site=/etc/nginx/conf.d/orbita.conf
	[ -d /etc/nginx/sites-available ] && site=/etc/nginx/sites-available/orbita.conf
	if [ "$DRY" = 1 ]; then
		printf '    %s$ (записать %s и проверить nginx -t)%s\n' "$D" "$site" "$N"
		risky "Перезагрузить nginx (действующие сайты продолжат работать)" systemctl reload nginx
		if command -v certbot >/dev/null; then risky "Выпустить сертификат Let's Encrypt для $DOMAIN" certbot --nginx -d "$DOMAIN"; fi
	else
		cat >"$site" <<EOF
# Written by install.sh: Orbita at $DOMAIN.
server {
    listen 80;
    listen [::]:80;
    server_name $DOMAIN${APPS:+ .$APPS};
    client_max_body_size 0;
    proxy_request_buffering off;
    proxy_buffering off;
    location / {
        proxy_pass http://127.0.0.1:$PORT;
        proxy_http_version 1.1;
        proxy_set_header Host \$host;
        proxy_set_header X-Forwarded-Proto \$scheme;
        proxy_set_header X-Forwarded-For \$proxy_add_x_forwarded_for;
        proxy_set_header Upgrade \$http_upgrade;
        proxy_set_header Connection \$http_connection;
        proxy_connect_timeout 30s;
        proxy_read_timeout 1h;
        proxy_send_timeout 1h;
    }
}
EOF
		chmod 644 "$site"
		created "$site"
		remember NGINX_SITE "$site"
		if [ -d /etc/nginx/sites-enabled ]; then
			ln -sf "$site" /etc/nginx/sites-enabled/orbita.conf
			created /etc/nginx/sites-enabled/orbita.conf
		fi
		if nginx -t >>"$LOG" 2>&1; then
			risky "Перезагрузить nginx (действующие сайты продолжат работать)" systemctl reload nginx || true
		else
			rm -f "$site" /etc/nginx/sites-enabled/orbita.conf
			warn "nginx отклонил конфигурацию; файл Орбиты удалён, прежняя конфигурация не изменена. Подробности в $LOG"
		fi
		if command -v certbot >/dev/null; then
			mail=${EMAIL:+-m $EMAIL}
			risky "Выпустить сертификат Let's Encrypt для $DOMAIN (certbot изменит файл Орбиты в nginx)" certbot --nginx -d "$DOMAIN" --non-interactive --agree-tos ${mail:---register-unsafely-without-email} --redirect || true
		else
			warn "certbot не найден: сертификат нужно выпустить отдельно (например, apt-get install certbot python3-certbot-nginx)"
		fi
		[ -n "$APPS" ] && warn "Для проектов на *.$APPS нужен сертификат на каждое имя; проще всего это делает Caddy (см. README)"
	fi
	;;
none)
	if [ -n "$DOMAIN" ]; then
		title "5. HTTPS: настройте существующий прокси"
		info "Направьте $DOMAIN${APPS:+ и *.$APPS} на http://127.0.0.1:$PORT (без буферизации ответов: панель получает обновления потоком)."
		if [ "$WEB" = apache2 ] || [ "$WEB" = httpd ]; then
			info "Для Apache (модули proxy, proxy_http, ssl):"
			cat <<EOF
    <VirtualHost *:443>
        ServerName $DOMAIN
        ProxyPreserveHost On
        ProxyPass / http://127.0.0.1:$PORT/ flushpackets=on timeout=3600
        ProxyPassReverse / http://127.0.0.1:$PORT/
        # SSLEngine on и пути к сертификату, как у других сайтов этого сервера
    </VirtualHost>
EOF
		elif [ -n "$TRAEFIK" ]; then
			info "Прокси работает в контейнере $TRAEFIK: адрес 127.0.0.1 сервера ему недоступен."
			info "Запустите установку с --port и опубликуйте Main на адресе моста Docker, либо подключите прокси к сети хоста."
		fi
	fi
	;;
esac

# The address and the project domain go to the settings of the cluster, so
# the panel, links and webhooks use them without further setup.
if [ -n "$DOMAIN" ]; then
	set_args=(-server "http://127.0.0.1:$PORT" -public-url "https://$DOMAIN")
	[ -n "$APPS" ] && set_args+=(-apps "$APPS")
	[ -n "$CLUSTER_NAME" ] && set_args+=(-name "$CLUSTER_NAME")
	if [ "$DRY" = 1 ]; then
		printf '    %s$ orbita settings %s%s\n' "$D" "${set_args[*]}" "$N"
	else
		adm=$(sed -n 's/^CLUSTER_ADMIN_TOKEN=//p' "$ETC/main.env")
		if CLUSTER_ADMIN_TOKEN=$adm "$OPT/cluster" settings "${set_args[@]}" >>"$LOG" 2>&1; then
			good "В настройках кластера записаны адрес https://$DOMAIN${APPS:+ и домен проектов $APPS}"
		else
			warn "Не удалось записать настройки кластера (если включён вход с кодом, ключ без кода не принимается); задайте адрес в панели: «Настройки → Общие». Подробности в $LOG"
		fi
	fi
fi

# ---- 6. Firewall ----
if [ "$PROXY" != none ] && [ -n "$DOMAIN" ]; then
	title "6. Файрвол"
	case "$FW_KIND" in
	ufw)
		if ufw status | grep -qE '^(80|443)(/tcp)?[[:space:]].*ALLOW|^(Nginx|Apache|WWW).*Full.*ALLOW'; then
			good "ufw уже пропускает HTTP/HTTPS"
		else
			risky "Разрешить в ufw входящие 80/tcp и 443/tcp (остальные правила не меняются)" sh -c 'ufw allow 80/tcp && ufw allow 443/tcp' || true
		fi
		;;
	firewalld)
		if firewall-cmd --list-services | grep -qw https; then
			good "firewalld уже пропускает HTTPS"
		else
			risky "Разрешить в firewalld http и https (постоянно; применение без разрыва соединений)" sh -c 'firewall-cmd --permanent --add-service=http --add-service=https && firewall-cmd --reload' || true
		fi
		;;
	custom)
		warn "Файрвол настроен вручную ($FW): установщик его не меняет. Откройте входящие 80/tcp и 443/tcp сами, например:"
		info "  iptables -I INPUT -p tcp -m multiport --dports 80,443 -j ACCEPT"
		;;
	*) good "Файрвол не активен; проверьте правила у провайдера (security group), если они есть" ;;
	esac
fi

# ---- 7. Agent on this server ----
if [ "$AGENT" = yes ]; then
	title "7. Агент на этом сервере"
	adm=$(sed -n 's/^CLUSTER_ADMIN_TOKEN=//p' "$ETC/main.env" 2>/dev/null || true)
	name=$agent_name
	if [ "$DRY" = 1 ]; then
		if [ -f "$ETC/agent.env" ]; then
			info "Сохранить прежний ключ и данные агента $name"
		else
			info "Выпустить ключ устройства $name и запустить агент"
		fi
	elif [ -f "$ETC/agent.env" ] && [ "$MODE" = native ]; then
		good "Агент уже настроен"
	elif [ -n "$old_agent" ] &&
		[ "$(docker inspect -f '{{.State.Running}} {{.Image}} {{.HostConfig.NetworkMode}}' "$old_agent")" = \
		  "$(docker inspect -f 'true {{.Image}} container:{{.Id}}' orbita-main)" ]; then
		# Restarting an unchanged agent would interrupt active jobs and
		# leave its name reserved on the running Main until lease expiry.
		good "Агент $name уже запущен с текущим Main"
	else
		if [ ! -f "$ETC/agent.env" ]; then
			tok=$(curl -fsS -X POST -H "Authorization: Bearer $adm" -d "{\"Action\":\"issue\",\"Name\":\"$name\"}" "http://127.0.0.1:$PORT/action" | sed -n 's/.*"Token":"\([^"]*\)".*/\1/p')
			[ -n "$tok" ] || fail "Main не выпустил ключ устройства (возможно, устройство $name уже есть)"
			printf 'CLUSTER_WORKER_TOKEN=%s\n' "$tok" >"$ETC/agent.env"
			chmod 600 "$ETC/agent.env"
		fi
		remember AGENT_NAME "$name"
		if [ "$MODE" = docker ]; then
			# The old agent shares the previous Main's network namespace.
			# Rejoin the current Main with the original identity and volume.
			if [ -n "$old_agent" ]; then
				run docker stop "$old_agent"
				run docker rename "$old_agent" "orbita-agent-before-${old_agent:0:12}"
			fi
			run docker run -d --name "orbita-agent" --restart unless-stopped --network container:orbita-main \
				--read-only --tmpfs /tmp:exec,size=2g -v orbita-agent-data:/data --cap-drop=ALL --security-opt=no-new-privileges \
				--env-file "$ETC/agent.env" "$IMAGE" worker -server http://127.0.0.1:8080 -name "$name" -cpu max -memory-mib max -profiles /opt/orbita/docker.json
			[ "$(docker inspect -f '{{.State.Running}}' orbita-agent)" = true ] || fail "агент не запущен. Проверьте docker logs orbita-agent"
			if [ -n "$old_agent" ]; then run docker rm "$old_agent"; fi
		else
			cat >/etc/systemd/system/orbita-agent.service <<EOF
[Unit]
Description=Orbita agent
After=orbita-main.service

[Service]
User=orbita
EnvironmentFile=$ETC/agent.env
Environment=ORBITA_WORK_DIR=$DATA/agent
ExecStart=$DATA/agent/bin/orbita worker -server http://127.0.0.1:$PORT -name $name -cpu max -memory-mib max
Restart=always
RestartSec=5
NoNewPrivileges=true

[Install]
WantedBy=multi-user.target
EOF
			created /etc/systemd/system/orbita-agent.service
			# The agent runs from a folder it owns, so it can update itself.
			run mkdir -p "$DATA/agent/bin"
			run install -m 755 "$BUNDLE/bin/cluster" "$DATA/agent/bin/orbita"
			run chown -R orbita:orbita "$DATA/agent"
			run systemctl daemon-reload
			run systemctl enable --now orbita-agent
		fi
		good "Агент $name запущен. Проверьте подключение на вкладке «Устройства»"
	fi
fi

# ---- Result ----
title "Готово"
if [ "$DRY" = 1 ]; then
	info "Это был пробный запуск: ничего не изменено. Уберите --dry-run, чтобы установить."
	exit 0
fi
if [ -n "$DOMAIN" ] && [ "$PROXY" != none ]; then
	info "Панель:  ${C}https://$DOMAIN${N}"
else
	info "Панель доступна только с сервера. С вашего компьютера откройте туннель:"
	info "  ssh -L $PORT:127.0.0.1:$PORT $(whoami)@<адрес сервера>    и затем http://127.0.0.1:$PORT"
fi
info "Ключ администратора: sudo grep '^CLUSTER_ADMIN_TOKEN=' $ETC/main.env  (значение после «=»)"
info "Журнал Main: $([ "$MODE" = docker ] && echo "docker logs -f orbita-main" || echo "journalctl -u orbita-main -f")"
info "Журнал установки: $LOG; удаление: sudo ./install.sh --uninstall"
if [ -n "$EXISTING" ]; then
	info "Проверьте устройства, задания и скачивание файлов в панели. Сохраните новую резервную копию в «Настройках»."
else
	info "После входа откроется мастер первоначальной настройки. Скачайте резервную копию в «Настройках»."
fi
if [ ${#SKIPPED[@]} -gt 0 ]; then
	title "Пропущенные шаги: выполните их, когда будет удобно"
	printf '  %s\n' "${SKIPPED[@]}"
fi
