#!/usr/bin/env bash
# Orbita: installation wizard for a Linux server (VPS).
#
# It first looks around without changing anything: the system, Docker and
# the projects already running in it, what listens on ports 80 and 443,
# web servers, the firewall and an earlier installation. Then it shows a
# plan. Safe steps run after one confirmation; steps that may interrupt
# running services (restarts, firewall rules, web server reloads) ask one
# by one. The question comes before the step changes anything, so a skipped
# step leaves the server as it was.
#
#   sudo ./install.sh                 the wizard
#   sudo ./install.sh --dry-run       show the plan and the commands only
#   sudo ./install.sh --uninstall     remove what the installer added
#
# Run it from the unpacked Orbita bundle (bin/cluster, bin/cluster-amd64.tar).

set -Eeuo pipefail
umask 077
# This file speaks Russian, install.en.sh is made from it (native/i18n.go).
# --lang or ORBITA_LANG choose, else the locale of the one who runs it.
SPEAK=${ORBITA_LANG:-${LC_ALL:-${LC_MESSAGES:-${LANG:-en}}}}
for ((i = 1; i <= $#; i++)); do
	if [ "${!i}" = --lang ]; then j=$((i + 1)); SPEAK=${!j:-en}; fi
done
case "$SPEAK" in ru*) SPEAK=ru ;; *) SPEAK=en ;; esac
case "$(basename "${BASH_SOURCE[0]}")" in
install.sh)
	other=$(dirname "${BASH_SOURCE[0]}")/install.$SPEAK.sh
	if [ "$SPEAK" != ru ] && [ -f "$other" ]; then exec bash "$other" "$@"; fi
	SPEAK=ru
	;;
*) SPEAK=en ;;
esac
# Tools must answer in English for the checks below. Without a UTF-8 locale
# bash compares bytes, so patterns must not hold Cyrillic in [brackets].
# With pipefail "| grep -q" may fail on a match: send the output to /dev/null.
if locale -a 2>/dev/null | grep -iE '^C\.utf-?8$' >/dev/null; then export LC_ALL=C.UTF-8; else export LC_ALL=C; fi
unset LANGUAGE

BUNDLE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
ETC=/etc/orbita
DATA=/var/lib/orbita
OPT=/opt/orbita
STATE=$ETC/install.state
LOG=/var/log/orbita-install.log
IMAGE=local/cluster-node:1.14.0

ARGS=("$@")
DRY=0 YES=0 UNINSTALL=0 PURGE=0
MODE="" DOMAIN="" APPS="" PORT="" PROXY="" EMAIL="" CLUSTER_NAME=""
DATABASE_ENV="" AGENT="" RESTART=0
BACKUPS=/var/backups/orbita

usage() {
	cat <<'EOF'
Usage: sudo ./install.sh [options]

  --dry-run            show the plan and the commands without making changes
  --yes                do not request confirmation of safe steps (risky steps are still confirmed)
  --restart            restart Main during an update without confirmation (for use without a terminal)
  --mode docker|native method of installing Main (determined by the system by default)
  --database-env FILE  file with ORBITA_DATABASE_URL of an external PostgreSQL database;
                       required for --mode native, in Docker the database is created automatically
  --domain NAME        address of the panel, for example cluster.example.com (HTTPS)
  --apps NAME          domain for projects, for example apps.example.com
  --port N             local port of Main (by default, the first free port from 18080)
  --proxy caddy|nginx|none   method of publishing Main over HTTPS
  --agent yes|no       whether an agent is to be run on this server
  --email ADDR         address for Let's Encrypt (certbot)
  --name NAME          name of the cluster in the panel
  --lang ru|en         language of the installer and of a new cluster
  --uninstall          remove the components added by the installer (the data is retained)
  --purge              together with --uninstall, also delete the data
EOF
}

# need OPTION VALUE...: the option takes a value.
need() { [ $# -ge 2 ] && [ -n "$2" ] || { echo "The option $1 requires a value" >&2; exit 2; }; }
while [ $# -gt 0 ]; do
	case "$1" in
	--dry-run) DRY=1 ;;
	--yes | -y) YES=1 ;;
	--restart) RESTART=1 ;;
	--mode) need "$@"; MODE=$2; shift ;;
	--database-env) need "$@"; DATABASE_ENV=$2; shift ;;
	--domain) need "$@"; DOMAIN=$2; shift ;;
	--apps) need "$@"; APPS=$2; shift ;;
	--port) need "$@"; PORT=$2; shift ;;
	--proxy) need "$@"; PROXY=$2; shift ;;
	--agent) need "$@"; AGENT=$2; shift ;;
	--email) need "$@"; EMAIL=$2; shift ;;
	--name) need "$@"; CLUSTER_NAME=$2; shift ;;
	--uninstall) UNINSTALL=1 ;;
	--purge) PURGE=1 ;;
	--lang) need "$@"; shift ;;
	-h | --help) usage; exit 0 ;;
	*) echo "Unknown option: $1" >&2; usage; exit 2 ;;
	esac
	shift
done
case "$PROXY" in "" | caddy | caddy-existing | nginx | none) ;; *) echo "--proxy: caddy, nginx or none" >&2; exit 2 ;; esac
case "$AGENT" in "" | yes | no) ;; *) echo "--agent: yes or no" >&2; exit 2 ;; esac
[ "$PURGE" = 0 ] || [ "$UNINSTALL" = 1 ] || { echo "--purge is used together with --uninstall" >&2; exit 2; }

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
fail() { printf '%sError:%s %s\n' "$R" "$N" "$*" >&2; exit 1; }
# The log file appears with the first change: a refusal leaves nothing behind.
LOG_OPEN=0 LOG_EARLY=""
log() {
	[ "$DRY" = 0 ] || return 0
	local line
	line="$(date '+%F %T') $*"
	if [ "$LOG_OPEN" = 1 ]; then printf '%s\n' "$line" >>"$LOG" 2>/dev/null || true; else LOG_EARLY+="$line"$'\n'; fi
}
open_log() {
	[ "$DRY" = 0 ] && [ "$LOG_OPEN" = 0 ] || return 0
	mkdir -p "$(dirname "$LOG")"
	touch "$LOG"
	chmod 600 "$LOG"
	LOG_OPEN=1
	printf '%s' "$LOG_EARLY" >>"$LOG"
}
failed() {
	[ "$LOG_OPEN" = 1 ] || fail "the command on line $1 terminated with an error; no changes had been made"
	tail -n 5 "$LOG" | sed 's/^/    /' >&2
	fail "the command on line $1 terminated with an error; details are given in $LOG"
}
trap 'failed $LINENO' ERR

INTERACTIVE=0
[ -t 0 ] && INTERACTIVE=1

# confirm QUESTION [default y|n]: asks even with --yes. An unclear answer is
# asked again; the end of input means no. The Russian letters are whole
# patterns, never a [set]: see the locale above.
confirm() {
	local q=$1 def=${2:-n} a hint
	if [ "$def" = y ]; then hint="Y/n"; else hint="y/N"; fi
	while :; do
		read -r -p "  $q [$hint] " a || { echo; return 1; }
		case "${a:-$def}" in
		y | Y | yes | Yes | YES) return 0 ;;
		n | N | no | No | NO) return 1 ;;
		*) info "Enter y (yes) or n (no)" ;;
		esac
	done
}

# ask QUESTION [default y|n]: a question about a safe step.
ask() {
	local def=${2:-y}
	if [ "$YES" = 1 ] && [ "$def" = y ]; then return 0; fi
	if [ "$INTERACTIVE" = 0 ]; then [ "$def" = y ]; return; fi
	confirm "$1" "$def"
}

# choose QUESTION DEFAULT OPTION...: one of the options, by number.
choose() {
	local q=$1 def=$2 i=1 a o
	shift 2
	if [ "$INTERACTIVE" = 0 ] || [ "$YES" = 1 ]; then echo "$def"; return; fi
	printf '  %s\n' "$q" >&2
	for o in "$@"; do printf '    %d) %s%s\n' "$i" "${o#*|}" "$([ "${o%%|*}" = "$def" ] && echo '  (default)')" >&2; i=$((i + 1)); done
	while :; do
		read -r -p "  Number [1-$#]: " a || a=""
		if [ -z "$a" ]; then echo "$def"; return; fi
		i=1
		for o in "$@"; do [ "$a" = "$i" ] && { echo "${o%%|*}"; return; }; i=$((i + 1)); done
		printf '  Enter a number from 1 to %d\n' "$#" >&2
	done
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

# showcmd prints a command as it would be typed.
showcmd() {
	if [ "$1" = sh ] && [ "$2" = -c ]; then printf '%s' "$3"; else printf '%q ' "$@"; fi
}

# allow LABEL LATER: whether to make a step that may interrupt running
# services. Ask before the step touches anything. LATER is what to run when
# the step is skipped.
SKIPPED=()
allow() {
	local label=$1 later=$2 a
	if [ "$DRY" = 1 ]; then
		printf '  %s[risk]%s %s\n    %s$ %s%s\n' "$Y" "$N" "$label" "$D" "$later" "$N"
		return 0
	fi
	if [ "$INTERACTIVE" = 0 ]; then
		warn "Skipped without confirmation: $label"
		SKIPPED+=("$label: $later")
		return 1
	fi
	printf '\n  %s[risk]%s %s\n    $ %s\n' "$Y" "$N" "$label" "$later"
	if confirm "Execute? y - yes, n - skip" n; then return 0; fi
	log "skipped: $label"
	SKIPPED+=("$label: $later")
	info "Skipped; the command will be included in the final list"
	return 1
}

# risky LABEL CMD...: one command that may interrupt running services.
risky() {
	local label=$1
	shift
	allow "$label" "$(showcmd "$@")" || return 1
	[ "$DRY" = 0 ] || return 0
	log "risky: $*"
	if "$@" >>"$LOG" 2>&1; then
		good "Done"
	else
		warn "The command terminated with an error; details are given in $LOG"
		SKIPPED+=("$label (error): $(showcmd "$@")")
		return 1
	fi
}

# restart_main CMD...: the restart itself was confirmed before the first
# change (section 3).
restart_main() {
	[ "$DRY" = 1 ] || info "Restart Main…"
	run "$@" && return 0
	if roll_back; then fail "the update failed; $FROM is operating again. The cause is given in $LOG"; fi
	fail "Main was not restarted; details are given in $LOG. Copy of the previous state: ${BACKUP:-none}"
}

# main_api PATH BODY: a request with the administrator's key, which stays
# out of the list of processes.
main_api() {
	curl --max-time 120 -fsS -K - "http://127.0.0.1:$PORT/$1" ${2:+-X POST -d "$2"} \
		<<<"header = \"Authorization: Bearer $(sed -n 's/^CLUSTER_ADMIN_TOKEN=//p' "$ETC/main.env")\""
}

# newer A B: version A comes after version B.
newer() { [ "$1" != "$2" ] && [ "$(printf '%s\n%s\n' "$1" "$2" | sort -V | tail -1)" = "$1" ]; }

# main_version prints the version of Main that answers on a port.
main_version() {
	curl --max-time 3 -fsS "http://127.0.0.1:$1/healthz" 2>/dev/null | sed -n 's/.*"Version":"\([0-9.]*\)".*/\1/p' || true
}

# docker_agent IMAGE NAME starts the agent next to Main. The old agent shares
# the previous Main's network namespace: rejoin the current Main with the
# original identity and volume.
docker_agent() {
	if [ -n "$old_agent" ]; then
		run docker stop "$old_agent"
		run docker rename "$old_agent" "orbita-agent-before-${old_agent:0:12}"
	fi
	run docker run -d --name "orbita-agent" --restart unless-stopped --network container:orbita-main \
		--read-only --tmpfs /tmp:exec,size=2g -v orbita-agent-data:/data --cap-drop=ALL --security-opt=no-new-privileges \
		--env-file "$ETC/agent.env" "$1" worker -server http://127.0.0.1:8080 -name "$2" -cpu max -memory-mib max -profiles /opt/orbita/docker.json
}

# roll_back returns the previous program after an update whose Main does not
# answer. Only between versions that share the format of the database: Main
# 1.6 and older must not open what a newer one has converted.
roll_back() {
	local i image
	if [ -z "$BACKUP" ] || [ -z "$FROM" ] || newer 1.7 "$FROM"; then return 1; fi
	warn "The new Main does not respond. Restoring version $FROM…"
	if [ "$MODE" = docker ]; then
		docker logs --tail 50 orbita-main >>"$LOG" 2>&1 || true
		[ -f "$BACKUP/compose.yaml" ] && cp -a "$BACKUP/compose.yaml" "$OPT/compose.yaml" &&
			docker compose -p orbita -f "$OPT/compose.yaml" up -d main >>"$LOG" 2>&1 || return 1
	else
		journalctl -u orbita-main -n 50 --no-pager >>"$LOG" 2>&1 || true
		# Files the update left alone are the same files as in the backup.
		if [ -d "$BACKUP/opt" ]; then
			rm -rf "$OPT.failed"
			mv "$OPT" "$OPT.failed" && cp -a "$BACKUP/opt" "$OPT" || return 1
			rm -rf "$OPT.failed"
		fi
		install -m 755 "$BACKUP/orbita" /usr/local/bin/orbita.new && mv /usr/local/bin/orbita.new /usr/local/bin/orbita || return 1
		[ ! -f "$BACKUP/orbita-main.service" ] || cp -a "$BACKUP/orbita-main.service" /etc/systemd/system/ || return 1
		systemctl daemon-reload
		systemctl reset-failed orbita-main 2>/dev/null || true
		systemctl restart orbita-main >>"$LOG" 2>&1 || return 1
	fi
	[ "$OLD_PORT" = "$PORT" ] || remember PORT "$OLD_PORT"
	for ((i = 0; i < 90; i++)); do
		if [ "$(main_version "$OLD_PORT")" = "$FROM" ]; then
			if [ "$MODE" = docker ] && [ -n "$old_agent" ]; then
				image=$(docker inspect -f '{{.Config.Image}}' orbita-main)
				if docker_agent "$image" "$agent_name"; then run docker rm "$old_agent" || true; else warn "The agent on this server is not running; verify docker logs orbita-agent"; fi
			fi
			return 0
		fi
		sleep 1
	done
	return 1
}

# backup_state saves what an update may change: keys, the program and the
# state of Main. A newer Main may convert the database so that the previous
# version no longer opens it.
BACKUP=""
backup_state() {
	local pg saved="" id PORT=$PORT
	[ -z "$(recall PORT)" ] || PORT=$(recall PORT) # --port may change it
	BACKUP=$BACKUPS/$(date +%Y%m%d-%H%M%S)
	mkdir -p "$BACKUP"
	chmod 700 "$BACKUPS" "$BACKUP"
	cp -a "$ETC/." "$BACKUP/etc"
	[ ! -f "$OPT/compose.yaml" ] || cp -a "$OPT/compose.yaml" "$BACKUP/"
	[ ! -f /etc/systemd/system/orbita-main.service ] || cp -a /etc/systemd/system/orbita-main.service "$BACKUP/"
	if [ "$MODE" = docker ]; then
		id=$(docker inspect -f '{{.Image}}' orbita-main 2>/dev/null || true)
		[ -z "$id" ] || docker tag "$id" local/cluster-node:previous >>"$LOG" 2>&1 || true
		pg=$(docker ps -q --filter label=com.docker.compose.project=orbita --filter label=com.docker.compose.service=postgres | head -1)
		if [ -n "$pg" ]; then
			if docker exec "$pg" pg_dump -U postgres -Fc orbita >"$BACKUP/orbita.dump" 2>>"$LOG" && [ -s "$BACKUP/orbita.dump" ]; then
				saved="the PostgreSQL database"
			else
				rm -f "$BACKUP/orbita.dump"
			fi
		fi
		if docker cp orbita-main:/data/jobs.json "$BACKUP/" >>"$LOG" 2>&1 &&
			! docker cp orbita-main:/data/jobs.json.postgres "$BACKUP/" >>"$LOG" 2>&1; then
			saved=jobs.json
		fi
	else
		cp -a /usr/local/bin/orbita "$BACKUP/orbita"
		# The agents Main hands out go back together with it. Hard links
		# take no space; the update replaces the files, not their contents.
		cp -al "$OPT" "$BACKUP/opt" 2>/dev/null || { rm -rf "$BACKUP/opt"; cp -a "$OPT" "$BACKUP/opt"; }
		if [ -f "$DATA/jobs.json" ]; then
			cp -a "$DATA/jobs.json" "$BACKUP/"
			[ -f "$DATA/jobs.json.postgres" ] || saved=jobs.json
		fi
	fi
	if [ -z "$saved" ]; then
		if main_api backup "" >"$BACKUP/orbita-backup.json" 2>>"$LOG" && [ -s "$BACKUP/orbita-backup.json" ]; then
			saved="a backup of Main"
		else
			rm -f "$BACKUP/orbita-backup.json"
		fi
	fi
	if [ -n "$saved" ]; then
		good "Copy before the update ($saved): $BACKUP"
		return
	fi
	warn "The state of Main could not be saved (if two-step sign-in is enabled, the key is not accepted without a code). Download a backup in the panel: “Settings”"
	if [ "$INTERACTIVE" = 0 ] || ! confirm "Continue the update without a recent copy?" n; then
		info "Update cancelled; the installation is unchanged."
		exit 1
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
		echo "Administrator privileges are required; restarting via sudo…"
		exec sudo -E bash "$0" "${ARGS[@]}"
	fi
	[ "$DRY" = 1 ] || fail "run the installer as root or via sudo"
	warn "Dry run without root privileges: some information may be unavailable"
fi
log "install.sh ${ARGS[*]}"

# ---- Removal ----
if [ "$UNINSTALL" = 1 ]; then
	title "Removing Orbita"
	mode=$(recall MODE)
	[ -n "$mode" ] || warn "No installation information was found in $STATE; the detected components will be removed"
	info "Main, the agent and Caddy added by the installer will be stopped and removed."
	[ "$PURGE" = 1 ] && warn "The cluster data (tasks, files on Main, keys) will be permanently deleted" || info "The data remains in $DATA and in Docker volumes."
	[ "$INTERACTIVE" = 1 ] || [ "$DRY" = 1 ] || fail "removal must be confirmed in a terminal"
	[ "$DRY" = 1 ] || confirm "Continue?" n || { info "No changes have been made."; exit 0; }
	open_log
	stopped=1
	if command -v docker >/dev/null && [ -n "$(docker ps -aq --filter 'name=^/orbita-agent$' 2>/dev/null)" ] && [ "$(recall AGENT)" != no ]; then
		risky "Stop and remove the agent container" docker rm -f orbita-agent || stopped=0
	fi
	if command -v docker >/dev/null && [ -f "$OPT/compose.yaml" ]; then
		risky "Stop the Orbita containers" docker compose -p orbita -f "$OPT/compose.yaml" down $([ "$PURGE" = 1 ] && echo -v) || stopped=0
	fi
	for unit in orbita-main orbita-agent; do
		if [ -f "/etc/systemd/system/$unit.service" ]; then
			risky "Stop the service $unit" systemctl disable --now "$unit" || stopped=0
		fi
	done
	if [ "$stopped" = 0 ]; then
		warn "Not all components were stopped; therefore, files, keys and data are not deleted. Repeat the removal later."
		exit 1
	fi
	for unit in orbita-main orbita-agent; do
		[ ! -f "/etc/systemd/system/$unit.service" ] || run rm -f "/etc/systemd/system/$unit.service"
	done
	command -v systemctl >/dev/null && run systemctl daemon-reload || true
	if [ -f "$STATE" ]; then
		while IFS='=' read -r k v; do
			# Links go too, also when their target went first.
			case "$k" in FILE_*) if [ -e "$v" ] || [ -L "$v" ]; then run rm -f "$v"; fi ;; esac
		done <"$STATE"
		if [ -n "$(recall NGINX_SITE)" ]; then
			risky "Reload nginx without the Orbita configuration" sh -c 'nginx -t && systemctl reload nginx' || true
		fi
		if [ -n "$(recall CADDY_IMPORT)" ]; then
			run sed -i '\#import /etc/caddy/orbita.caddy#d' /etc/caddy/Caddyfile
			risky "Reload Caddy without the Orbita configuration" systemctl reload caddy || true
		fi
	fi
	if grep -qs "Written by install.sh" /etc/caddy/Caddyfile && [ -f "$ETC/Caddyfile.original" ]; then
		if allow "Restore the previous /etc/caddy/Caddyfile and reload Caddy" "cp $ETC/Caddyfile.original /etc/caddy/Caddyfile && systemctl reload caddy"; then
			run cp "$ETC/Caddyfile.original" /etc/caddy/Caddyfile
			run systemctl reload caddy || warn "Caddy was not reloaded; details are given in $LOG"
		fi
	fi
	run rm -f /usr/local/bin/orbita /usr/local/bin/orbita.new
	if [ "$PURGE" = 1 ] && command -v docker >/dev/null; then
		for volume in orbita-agent-data orbita_caddy_data orbita_caddy_config; do
			docker volume inspect "$volume" >/dev/null 2>&1 || continue
			run docker volume rm "$volume" || warn "Volume $volume was not deleted; details are given in $LOG"
		done
	fi
	if [ "$PURGE" = 1 ]; then run rm -rf "$DATA" "$ETC" "$OPT"; else run rm -f "$STATE"; fi
	good "Done"
	[ ${#SKIPPED[@]} -gt 0 ] && { title "Skipped steps"; printf '  %s\n' "${SKIPPED[@]}"; }
	exit 0
fi

# ---- 1. What is here: nothing changes ----
title "1. Verification of the server (no changes are made)"

. /etc/os-release 2>/dev/null || true
OS_NAME=${PRETTY_NAME:-unknown system}
ARCH=$(uname -m)
CPUS=$(nproc 2>/dev/null || echo ?)
MEM=$(awk '/MemTotal/ {printf "%.1f", $2/1048576}' /proc/meminfo 2>/dev/null || echo ?)
DISK=$(df -BG --output=avail /var 2>/dev/null | tail -1 | tr -dc 0-9 || true)
DISK=${DISK:-?}
info "System: $OS_NAME, $ARCH, CPU $CPUS, memory $MEM GiB, free disk $DISK GiB"
[ "$ARCH" = x86_64 ] || fail "the bundle is built for x86_64 (amd64), whereas this server is $ARCH"
[ -f "$BUNDLE/bin/cluster" ] || fail "run the installer from the extracted bundle: bin/cluster is absent from its directory"
for tool in curl ss sed awk; do
	command -v "$tool" >/dev/null || fail "program $tool was not found; install the package $([ "$tool" = ss ] && echo iproute2 || echo "$tool") and retry the operation"
done
[ "$DISK" != "?" ] && [ "$DISK" -lt 2 ] && warn "Less than 2 GiB is available on the disk: Main requires space for its state and temporary files"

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
	good "Docker is operational: containers ${#CONTAINERS[@]}${projects:+, compose projects: $projects}"
	[ "$HAS_COMPOSE" = 1 ] || warn "No docker compose (the compose v2 plugin)"
elif [ "$HAS_DOCKER" = 1 ]; then
	warn "Docker is installed but does not respond (the service is stopped or privileges are insufficient)"
else
	info "Docker is not installed"
fi

# Who listens on a port: a process name or "-".
port_owner() {
	local p=$1 line
	line=$(ss -ltnpH "( sport = :$p )" 2>/dev/null | head -1 || true)
	[ -z "$line" ] && { echo "-"; return; }
	echo "$line" | grep -o 'users:(("[^"]*"' | head -1 | sed -e 's/users:(("//' -e 's/"$//' || echo "occupied"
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
	if [ "$o" = "-" ]; then info "Port $p is free"; else info "Port $p is in use: $o${c:+ (container $c)}"; fi
done

WEB=""
for s in nginx caddy apache2 httpd; do
	if [ "$HAS_SYSTEMD" = 1 ] && systemctl is-active --quiet "$s" 2>/dev/null; then WEB=$s; break; fi
done
TRAEFIK=""
for c in "${CONTAINERS[@]}"; do
	case "$c" in *traefik* | *nginx-proxy* | *caddy* | *nginx*) TRAEFIK=${c%%|*}; break ;; esac
done
[ -n "$WEB" ] && info "Web server: $WEB (service)"
[ -n "$TRAEFIK" ] && [ -z "$WEB" ] && info "Reverse proxy in a container: $TRAEFIK"

FW="no" FW_KIND=""
if command -v ufw >/dev/null && ufw status 2>/dev/null | grep "Status: active" >/dev/null; then
	FW="ufw (on)" FW_KIND=ufw
elif command -v firewall-cmd >/dev/null && firewall-cmd --state >/dev/null 2>&1; then
	FW="firewalld (on)" FW_KIND=firewalld
elif command -v nft >/dev/null && nft list ruleset 2>/dev/null | grep 'hook input.*policy drop' >/dev/null; then
	FW="nftables with a default deny policy" FW_KIND=custom
elif command -v iptables >/dev/null && iptables -S INPUT 2>/dev/null | grep '^-P INPUT DROP' >/dev/null; then
	FW="iptables with a default deny policy" FW_KIND=custom
fi
info "Firewall: $FW"
[ "$FW_KIND" = ufw ] && [ "$DOCKER_OK" = 1 ] && info "Docker publishes ports bypassing ufw; Main will listen only on 127.0.0.1, which is safe"

EXISTING=""
if [ -f "$STATE" ]; then EXISTING=$(recall MODE); fi
if [ -z "$EXISTING" ] && [ "$DOCKER_OK" = 1 ] && docker ps -a --format '{{.Names}}' | grep -x orbita-main >/dev/null; then EXISTING=docker; fi
if [ -z "$EXISTING" ] && [ -f /etc/systemd/system/orbita-main.service ]; then EXISTING=native; fi
# Main that runs now is restarted by this run.
UPDATING=0
case "$EXISTING" in
docker) [ "$DOCKER_OK" = 1 ] && docker ps --format '{{.Names}}' | grep -x orbita-main >/dev/null && UPDATING=1 ;;
native) systemctl is-active --quiet orbita-main 2>/dev/null && UPDATING=1 ;;
esac
VERSION=${IMAGE##*:}
FROM="" OLD_PORT=$(recall PORT)
if [ -z "$OLD_PORT" ] && [ "$UPDATING" = 1 ]; then
	# Installed by hand: the port is in the configuration only.
	if [ "$EXISTING" = docker ]; then
		OLD_PORT=$(docker port orbita-main 8080/tcp 2>/dev/null | sed -n '1s/.*://p' || true)
	else
		OLD_PORT=$(sed -n 's/^ExecStart=.*-listen [^ ]*:\([0-9]*\).*/\1/p' /etc/systemd/system/orbita-main.service | tail -1)
	fi
fi
[ "$UPDATING" = 0 ] || [ -z "$OLD_PORT" ] || FROM=$(main_version "$OLD_PORT")
if [ -n "$FROM" ] && newer "$FROM" "$VERSION"; then
	fail "version $FROM is installed, whereas the bundle contains the older version $VERSION. Download a current bundle"
fi
if [ -n "$EXISTING" ]; then
	if [ -z "$FROM" ]; then
		warn "Orbita is already installed ($EXISTING): it will be updated to $VERSION; keys and data are retained"
	elif [ "$FROM" = "$VERSION" ]; then
		warn "Orbita $VERSION is already installed ($EXISTING): the program and settings will be rewritten; keys and data are retained"
	else
		warn "Updating Orbita $FROM → $VERSION ($EXISTING): keys and data are retained"
	fi
fi
# A standby does not answer until it leads: the checks below would take it
# for a failed update and return the previous version.
if { [ "$EXISTING" = native ] && systemctl cat orbita-main 2>/dev/null | grep -E '^ExecStart=.* -ha( |$)' >/dev/null; } ||
	{ [ "$EXISTING" = docker ] && docker inspect -f '{{join .Config.Cmd " "}}' orbita-main 2>/dev/null | grep -E '(^| )-ha( |$)' >/dev/null; }; then
	fail "this Main operates in the -ha mode. The installer supports only a single Main: update the controllers manually according to section 2.7 of the README"
fi

# ---- 2. Questions ----
title "2. Installation options"

if [ -z "$MODE" ]; then
	MODE=$EXISTING
	if [ -z "$MODE" ]; then
		if [ "$DOCKER_OK" = 1 ] && [ "$HAS_COMPOSE" = 1 ]; then def=docker; else def=native; fi
		opts=("native|systemd service (a program on the server)")
		[ "$DOCKER_OK" = 1 ] && [ "$HAS_COMPOSE" = 1 ] && opts=("docker|Docker container (does not affect other containers)" "${opts[@]}")
		MODE=$(choose "Method of running Main?" "$def" "${opts[@]}")
	fi
fi
if [ -n "$EXISTING" ] && [ "$MODE" != "$EXISTING" ]; then
	fail "the mode $EXISTING is installed. A change of mode requires a separate data transfer"
fi
case "$MODE" in
docker) [ "$DOCKER_OK" = 1 ] && [ "$HAS_COMPOSE" = 1 ] || fail "installation in Docker requires an operational Docker with compose" ;;
native) [ "$HAS_SYSTEMD" = 1 ] || fail "installation as a service requires systemd; select --mode docker" ;;
*) fail "--mode: docker or native" ;;
esac
[ "$MODE" != docker ] || [ -f "$BUNDLE/bin/cluster-amd64.tar" ] || fail "the bundle does not contain bin/cluster-amd64.tar"
good "Way: $MODE"
if [ ! -s "$ETC/main.env" ]; then
	if [ -n "$EXISTING" ] || [ -f "$DATA/jobs.json" ] || [ -f "$DATA/jobs.json.postgres" ] ||
		{ [ "$MODE" = docker ] && docker volume inspect orbita_queue >/dev/null 2>&1; }; then
		fail "restore $ETC/main.env from the previous installation. The administrator key must not be changed during an update"
	fi
elif ! grep -Eq '^CLUSTER_ADMIN_TOKEN=.{32,}$' "$ETC/main.env"; then
	fail "verify CLUSTER_ADMIN_TOKEN in $ETC/main.env"
fi

# Keep credentials out of argv, logs and the installation state. Never
# replace the password of an existing volume, even after an uninstall.
no_database="Main stores its state only in PostgreSQL. Prepare an empty database and a file with the single line ORBITA_DATABASE_URL=postgresql://…, then specify --database-env FILE. With --mode docker, the database is created automatically"
if [ "$MODE" = native ] && [ -z "$DATABASE_ENV" ] && [ ! -f "$ETC/postgres.env" ] && [ ! -f "$ETC/database.env" ] && [ -z "$(recall DATABASE | sed 's/^json$//')" ] &&
	! grep -qs '^ORBITA_DATABASE_URL=.' "$ETC/main.env"; then
	info "Main stores its state in PostgreSQL. Prepare an empty database and a file with the line ORBITA_DATABASE_URL=postgresql://…"
	DATABASE_ENV=$(prompt "Path to this file" "")
fi
DATABASE=""
if [ -f "$ETC/postgres.env" ]; then
	[ "$MODE" = docker ] && [ -z "$DATABASE_ENV" ] || fail "PostgreSQL in Docker is already configured. The database transfer is performed separately"
	DATABASE=managed
elif [ "$(recall DATABASE)" = managed ] || {
	[ -f "$ETC/database.env" ] &&
		grep -q '^ORBITA_DATABASE_URL=postgresql://orbita:[A-Za-z0-9]*@postgres:5432/orbita?sslmode=disable$' "$ETC/database.env"
}; then
	fail "restore $ETC/postgres.env from a backup"
elif [ -n "$DATABASE_ENV" ]; then
	[ -f "$DATABASE_ENV" ] && [ "$(grep -c . "$DATABASE_ENV")" = 1 ] && grep -q '^ORBITA_DATABASE_URL=postgres\(ql\)\?://.' "$DATABASE_ENV" ||
		fail "specify a file with the single line ORBITA_DATABASE_URL=postgresql://…"
	if [ -f "$ETC/database.env" ]; then
		cmp -s "$DATABASE_ENV" "$ETC/database.env" || fail "the file $ETC/database.env already exists and differs. To update the program, omit --database-env"
		DATABASE_ENV=""
	fi
	DATABASE=external
elif [ -f "$ETC/database.env" ]; then
	grep -q '^ORBITA_DATABASE_URL=.' "$ETC/database.env" || fail "check $ETC/database.env"
	DATABASE=external
elif [ -f "$ETC/main.env" ] && grep -q '^ORBITA_DATABASE_URL=.' "$ETC/main.env"; then
	DATABASE=main-env
elif [ "$(recall DATABASE)" = external ] || [ "$(recall DATABASE)" = main-env ]; then
	fail "the settings of the previous PostgreSQL database are absent. Restore the files in $ETC"
elif [ "$MODE" = docker ]; then
	DATABASE=managed
fi
[ -n "$DATABASE" ] || fail "$no_database"
if [ "$DATABASE" = managed ]; then
	[ -f "$BUNDLE/postgres-init.sql" ] && [ -f "$BUNDLE/compose.yaml" ] || fail "verify the presence of postgres-init.sql and compose.yaml in the bundle"
	if [ ! -f "$ETC/postgres.env" ]; then
		volumes=$(docker volume ls --format '{{.Name}}') || fail "unable to check the PostgreSQL volumes"
		if grep -Fxq orbita_pgdata <<<"$volumes"; then
			fail "the volume orbita_pgdata was found. Restore $ETC/postgres.env from that installation"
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
[[ "$PORT" =~ ^[1-9][0-9]{0,4}$ ]] && [ "$PORT" -le 65535 ] || fail "--port: specify a port from 1 to 65535"
if [ "$PORT" != "$(recall PORT)" ] && [ "$(port_owner "$PORT")" != "-" ] && { [ "$UPDATING" = 0 ] || [ -n "$(recall PORT)" ]; }; then
	fail "port $PORT is in use: $(port_owner "$PORT")"
fi
good "Main will listen on 127.0.0.1:$PORT (not directly accessible from outside)"

OLD_DOMAIN=$(recall DOMAIN)
OLD_APPS=$(recall APPS)
[ -n "$OLD_APPS" ] || OLD_APPS=$(sed -n 's/^ORBITA_HOSTING_DOMAIN=//p' "$ETC/main.env" 2>/dev/null | tail -1 || true)
[ -n "$APPS" ] || APPS=$OLD_APPS
[ -n "$DOMAIN" ] || DOMAIN=$OLD_DOMAIN
# Both names go into configuration files.
valid_domain() { [[ "$1" =~ ^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z0-9-]{2,}$ ]]; }
if [ -z "$DOMAIN" ] && [ -z "$EXISTING" ]; then
	info "The address of the panel is required for access over HTTPS and for connecting devices from other computers."
	DOMAIN=$(prompt "Address of the panel (for example cluster.example.com; if empty, only via an SSH tunnel)" "")
fi
DOMAIN=${DOMAIN,,}
[ -z "$DOMAIN" ] || valid_domain "$DOMAIN" || fail "the panel address must be a name of the form cluster.example.com, without https:// and a path; received “$DOMAIN”"
if [ -n "$DOMAIN" ]; then
	ips=$(getent ahostsv4 "$DOMAIN" 2>/dev/null | awk '{print $1}' | sort -u | paste -sd' ' - || true)
	mine=$(ip -4 -o addr show scope global 2>/dev/null | awk '{print $4}' | cut -d/ -f1 | paste -sd' ' - || true)
	if [ -z "$ips" ]; then
		warn "$DOMAIN does not yet point to any address: create a DNS A record for this server ($mine); otherwise, the certificate will not be issued"
	elif ! printf '%s\n' $mine | grep -xF -f <(printf '%s\n' $ips) >/dev/null; then
		warn "$DOMAIN points to $ips, whereas the server has the addresses $mine (this is normal behind NAT)"
	else
		good "$DOMAIN points to this server"
	fi
	[ -n "$APPS" ] || [ -n "$EXISTING" ] || APPS=$(prompt "Domain for hosted projects (for example apps.example.com; if empty, not required)" "")
	[ -n "$CLUSTER_NAME" ] || [ -n "$EXISTING" ] || CLUSTER_NAME=$(prompt "Cluster name (if empty, “Orbita”)" "")
fi

APPS=${APPS,,}
[ -z "$APPS" ] || valid_domain "$APPS" || fail "the project domain must be a name of the form apps.example.com; received “$APPS”"

# How Main reaches the internet over HTTPS.
if [ -z "$PROXY" ]; then
	PROXY=$(recall PROXY)
	if [ -z "$PROXY" ] && [ -n "$DOMAIN" ]; then
		if [ "$P80" = "-" ] && [ "$P443" = "-" ]; then
			PROXY=$(choose "Ports 80 and 443 are free. Method of configuring HTTPS?" caddy "caddy|Install Caddy: certificates from Let's Encrypt automatically" "none|Do not publish; to be configured manually")
		elif [ "$WEB" = nginx ]; then
			PROXY=$(choose "The ports are in use by nginx. Add Orbita to nginx as a separate file?" nginx "nginx|Yes: a separate file, verification with nginx -t, reload upon confirmation" "none|No; to be configured manually")
		elif [ "$WEB" = caddy ]; then
			PROXY=$(choose "The ports are in use by Caddy. Add Orbita to Caddy as a separate file?" caddy-existing "caddy-existing|Yes: a separate file and an import line, verification and reload upon confirmation" "none|No; to be configured manually")
		else
			info "Ports 80/443 are in use ($P80/$P443${TRAEFIK:+, $TRAEFIK}): the existing proxy is not changed."
			PROXY=none
		fi
	fi
fi
[ -n "$PROXY" ] || PROXY=none
[ "$PROXY" = none ] || [ -n "$DOMAIN" ] || fail "for --proxy $PROXY specify the panel address: --domain cluster.example.com"
# default_caddyfile: the Caddyfile is ours, empty or from the package, so it
# may be replaced. A server with sites of its own keeps its Caddyfile.
default_caddyfile() {
	local text
	grep -qs "Written by install.sh" /etc/caddy/Caddyfile && return 0
	text=$(grep -vsE '^[[:space:]]*(#|$)' /etc/caddy/Caddyfile | tr -d '[:space:]' || true)
	[ -z "$text" ] || [ "$text" = ':80{root*/usr/share/caddyfile_server}' ]
}
if [ "$PROXY" = caddy ] && [ "$MODE" = native ] && command -v caddy >/dev/null && ! default_caddyfile; then PROXY=caddy-existing; fi
[ "$PROXY" != caddy-existing ] || [ -f /etc/caddy/Caddyfile ] || fail "/etc/caddy/Caddyfile was not found"
[ "$PROXY" != nginx ] || command -v nginx >/dev/null || fail "nginx is not installed on this server"
if [ "$PROXY" = caddy ] && [ "$(recall HTTPS)" != yes ]; then
	for o in "$P80" "$P443"; do case "$o" in - | caddy) ;; *) fail "Caddy requires ports 80 and 443, but they are in use: $P80 and $P443. Select --proxy nginx or none" ;; esac; done
fi
good "HTTPS: $(case "$PROXY" in caddy) echo "Caddy (new)" ;; caddy-existing) echo "existing Caddy" ;; nginx) echo "nginx" ;; *) echo "not configured" ;; esac)"

[ -n "$AGENT" ] || AGENT=$(recall AGENT)
if [ -z "$AGENT" ] && [ -f "$ETC/agent.env" ]; then AGENT=yes; fi
if [ -z "$AGENT" ]; then
	if ask "Also run an agent on this server (the server will execute tasks and store data)?" n; then AGENT=yes; else AGENT=no; fi
fi

# Only manage a container created by this wizard. Keep the original
# device name if the host was renamed since installation.
agent_name=$(recall AGENT_NAME)
old_agent=""
if [ "$MODE" = docker ] && [ "$AGENT" = yes ]; then
	old_agent=$(docker ps -aq --no-trunc --filter 'name=^/orbita-agent$')
	if [ -n "$old_agent" ]; then
		grep -q '^CLUSTER_WORKER_TOKEN=.' "$ETC/agent.env" 2>/dev/null || fail "restore the device key in $ETC/agent.env"
		volume=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/data"}}{{.Name}}{{end}}{{end}}' "$old_agent")
		[ "$volume" = orbita-agent-data ] || fail "orbita-agent has a non-standard volume. Update this agent manually"
		agent_name=$(docker inspect -f '{{range .Config.Cmd}}{{println .}}{{end}}' "$old_agent" | awk 'prev == "-name" {print; exit} {prev=$0}')
		[ -n "$agent_name" ] || fail "unable to determine the name of the existing agent"
	fi
fi
if [ -z "$agent_name" ]; then agent_name=$(hostname -s 2>/dev/null || echo server); fi

# ---- 3. The plan ----
title "3. Plan"
info "Operations to be performed:"
info "  • the directories $ETC (keys, accessible to root only), $DATA (data), $OPT (agents for connecting devices)"
[ -f "$ETC/main.env" ] && info "  • the administrator key already exists and remains unchanged" || info "  • an administrator key is created in $ETC/main.env"
case "$DATABASE" in
managed) info "  • PostgreSQL 17 in Docker, the volume orbita_pgdata, the database port is not published" ;;
external|main-env) info "  • a connection to the specified PostgreSQL database" ;;
esac
if [ -n "$EXISTING" ]; then
	info "  • at the first start with an empty database, Main will transfer the existing state from jobs.json, leaving the file in place"
fi
if [ "$MODE" = docker ]; then
	info "  • the image $IMAGE is loaded; the compose project “orbita” with the container orbita-main (127.0.0.1:$PORT)"
else
	info "  • the program /usr/local/bin/orbita, the user orbita, the service orbita-main.service (127.0.0.1:$PORT)"
fi
case "$PROXY" in
caddy) info "  • Caddy on ports 80/443 for $DOMAIN${APPS:+ and *.$APPS}" ;;
caddy-existing) info "  • the file /etc/caddy/orbita.caddy and an import line in /etc/caddy/Caddyfile" ;;
nginx) info "  • an nginx configuration file for $DOMAIN; a certificate via certbot, if installed" ;;
esac
[ "$AGENT" = yes ] && info "  • an agent on this server"
info "The following will not be affected: other containers and compose projects, existing sites, firewall rules without confirmation, SSH."
[ "$DRY" = 1 ] && { title "Commands (dry run)"; }
if [ "$UPDATING" = 1 ]; then
	info "Before the changes, the state and keys are copied to $BACKUPS."
	[ -z "$FROM" ] || newer 1.7 "$FROM" || info "If version $VERSION does not start, the installer will restore $FROM."
	restart_note="Main will be restarted: a brief interruption of the panel, sites and tasks$([ "$MODE" = docker ] && [ "$AGENT" = yes ] && echo ', the local agent will reconnect' || true)"
	if [ "$DRY" = 1 ]; then
		printf '  %s[risk]%s %s\n' "$Y" "$N" "$restart_note"
	elif [ "$RESTART" = 0 ]; then
		[ "$INTERACTIVE" = 1 ] || fail "the update restarts Main: run it in a terminal or with the --restart parameter. No changes have been made"
		warn "$restart_note"
		confirm "Update now?" n || { info "Update cancelled; no changes have been made."; exit 0; }
	fi
	open_log
	[ "$DRY" = 1 ] || backup_state
elif [ "$DRY" = 0 ]; then
	[ "$INTERACTIVE" = 1 ] || [ "$YES" = 1 ] || fail "run it in a terminal or with the --yes parameter. No changes have been made"
	ask "Start the installation?" y || { info "Installation cancelled; no changes have been made."; exit 0; }
fi

# ---- 4. Installation ----
title "4. Installation"
open_log
run mkdir -p "$ETC" "$DATA" "$OPT"
run chmod 700 "$ETC"
run install -m 755 "$BUNDLE/bin/cluster" "$OPT/cluster"
for f in cluster.exe cluster-linux-arm64 cluster-darwin-arm64 cluster-darwin-amd64 cluster-android-arm64 orbita.apk agents.sig; do
	[ -f "$BUNDLE/bin/$f" ] && run install -m 644 "$BUNDLE/bin/$f" "$OPT/$f"
done

if [ ! -f "$ETC/main.env" ]; then
	if [ "$DRY" = 1 ]; then
		printf '    %s$ (create an administrator key in %s)%s\n' "$D" "$ETC/main.env" "$N"
	else
		key=$("$OPT/cluster" key)
		[ "${#key}" -ge 32 ] || fail "unable to create a key"
		printf 'CLUSTER_ADMIN_TOKEN=%s\nORBITA_LANG=%s\n' "$key" "$SPEAK" >"$ETC/main.env"
		chmod 600 "$ETC/main.env"
		good "Administrator key created"
	fi
fi
if [ "$DRY" = 0 ] && [ -n "$APPS" ] && ! grep -qxF "ORBITA_HOSTING_DOMAIN=$APPS" "$ETC/main.env"; then
	grep -v '^ORBITA_HOSTING_DOMAIN=' "$ETC/main.env" >"$ETC/main.env.tmp" || true
	printf 'ORBITA_HOSTING_DOMAIN=%s\n' "$APPS" >>"$ETC/main.env.tmp"
	mv "$ETC/main.env.tmp" "$ETC/main.env"
	chmod 600 "$ETC/main.env"
fi

# From here on a repeated run is an update: the keys exist.
remember MODE "$MODE"
remember PORT "$PORT"
remember DOMAIN "$DOMAIN"
remember APPS "$APPS"
remember PROXY "$PROXY"
remember AGENT "$AGENT"

database_file=""
case "$DATABASE" in
managed)
	run install -m 644 "$BUNDLE/postgres-init.sql" "$OPT/postgres-init.sql"
	if [ "$DRY" = 0 ]; then
		if [ ! -f "$ETC/postgres.env" ]; then
			admin_password=$("$OPT/cluster" key)
			app_password=$("$OPT/cluster" key)
			[ "${#admin_password}" -ge 32 ] && [ "${#app_password}" -ge 32 ] || fail "unable to create the PostgreSQL passwords"
			printf 'POSTGRES_PASSWORD=%s\nORBITA_PG_PASSWORD=%s\n' "$admin_password" "$app_password" >"$ETC/postgres.env"
		fi
		app_password=$(sed -n 's/^ORBITA_PG_PASSWORD=//p' "$ETC/postgres.env")
		[[ $app_password =~ ^[A-Za-z0-9]{32,}$ ]] || fail "check $ETC/postgres.env"
		dsn="ORBITA_DATABASE_URL=postgresql://orbita:$app_password@postgres:5432/orbita?sslmode=disable"
		if [ ! -f "$ETC/database.env" ]; then
			printf '%s\n' "$dsn" >"$ETC/database.env"
		elif [ "$(cat "$ETC/database.env")" != "$dsn" ]; then
			fail "the files postgres.env and database.env must belong to one installation"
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
		printf '    %s$ (write %s)%s\n' "$D" "$compose" "$N"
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
		docker compose -p orbita -f "$compose" config --quiet >>"$LOG" 2>&1 || fail "verify the Compose configuration"
		created "$compose"
	fi
	if [ "$UPDATING" = 1 ]; then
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
		printf '    %s$ (write %s)%s\n' "$D" "$unit" "$N"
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
	if [ "$UPDATING" = 1 ]; then
		run install -m 755 "$BUNDLE/bin/cluster" /usr/local/bin/orbita.new
		[ "$DRY" = 1 ] || mv "$unit.new" "$unit"
		run systemctl daemon-reload
		restart_main sh -c 'mv /usr/local/bin/orbita.new /usr/local/bin/orbita && systemctl restart orbita-main'
	else
		run install -m 755 "$BUNDLE/bin/cluster" /usr/local/bin/orbita
		[ "$DRY" = 1 ] || { mv "$unit.new" "$unit"; created "$unit"; }
		run systemctl daemon-reload
		run systemctl enable orbita-main
		run systemctl restart orbita-main # it may be stuck in restarts
	fi
fi

# Main answers on its port.
if [ "$DRY" = 0 ]; then
	tries=0
	# main_crashes: Main exits again and again. A long import of a database
	# keeps one process running and is left alone.
	main_crashes() {
		if [ "$MODE" = docker ]; then
			[ "$(docker inspect -f '{{.RestartCount}}' orbita-main 2>/dev/null || echo 0)" -ge 4 ]
		else
			[ "$(systemctl show -p NRestarts --value orbita-main 2>/dev/null || echo 0)" -ge 4 ]
		fi
	}
	info "Awaiting the start of Main (the transfer of a large database may take several minutes)…"
	until health=$(curl --max-time 3 -fsS "http://127.0.0.1:$PORT/healthz" 2>/dev/null); do
		tries=$((tries + 1))
		if [ "$tries" -ge 300 ] || { [ "$tries" -ge 20 ] && main_crashes; }; then
			if roll_back; then
				fail "version $VERSION did not start; $FROM is operating again. The data is unchanged. The cause is given in $LOG"
			fi
			fail "Main does not respond on 127.0.0.1:$PORT. Copy of the previous state: ${BACKUP:-none}. Verify the progress of the migration: $([ "$MODE" = docker ] && echo "docker logs orbita-main" || echo "journalctl -u orbita-main")"
		fi
		sleep 1
	done
	[[ "$health" == *"\"Version\":\"${IMAGE##*:}\""* && "$health" == *"\"Database\":\"PostgreSQL\""* ]] ||
		fail "another version of Main is running on port $PORT or another database type is selected"
	good "Main ${IMAGE##*:} is operating on 127.0.0.1:$PORT (PostgreSQL)"
fi

# ---- 5. HTTPS ----
caddy_site() {
	cat <<EOF
$DOMAIN {
	encode gzip
	reverse_proxy 127.0.0.1:$PORT
}
EOF
	if [ "$1" = yes ]; then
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
# The Caddyfile of a Caddy that serves nothing but Orbita.
caddyfile() {
	echo "# Written by install.sh"
	if [ -n "$APPS" ]; then
		printf '{\n\ton_demand_tls {\n\t\task http://127.0.0.1:%s/hosting/ask\n\t}\n}\n\n' "$PORT"
		caddy_site yes
	else
		caddy_site no
	fi
}
# put_back FILE BACKUP: the file as it was, or none if there was none.
put_back() { if [ -f "$2" ]; then cp -p "$2" "$1"; else rm -f "$1"; fi; }
again="sudo ./install.sh --proxy $PROXY"

HTTPS=no
case "$PROXY" in
caddy)
	title "5. HTTPS via Caddy"
	if [ "$MODE" = docker ]; then
		conf=$ETC/Caddyfile
		if [ "$DRY" = 1 ]; then
			printf '    %s$ (write %s and start the container orbita-caddy)%s\n' "$D" "$conf" "$N"
		else
			caddyfile >"$conf.new"
			changed=0
			cmp -s "$conf.new" "$conf" || changed=1
			# The container sees this very file: write into it, not over it.
			cat "$conf.new" >"$conf"
			rm -f "$conf.new"
			chmod 644 "$conf"
			created "$conf"
			caddy_ran=$(docker ps -q --filter 'name=^/orbita-caddy$')
			run docker compose -p orbita -f "$OPT/compose.yaml" up -d caddy
			if [ "$changed" = 1 ] && [ -n "$caddy_ran" ]; then
				run docker exec orbita-caddy caddy reload --config /etc/caddy/Caddyfile
			fi
			HTTPS=yes
		fi
	else
		conf=/etc/caddy/Caddyfile
		if ! command -v caddy >/dev/null; then
			if command -v apt-get >/dev/null && apt-cache show caddy >/dev/null 2>&1; then
				risky "Install the caddy package from the system repository" apt-get install -y caddy || PROXY=skipped
			elif command -v dnf >/dev/null; then
				risky "Install the caddy package (dnf)" dnf install -y caddy || PROXY=skipped
			else
				warn "The caddy package is unavailable in the repositories of this system; install Caddy manually and repeat: $again"
				PROXY=skipped
			fi
		fi
		if [ "$PROXY" = caddy ] && [ "$DRY" = 0 ]; then
			caddyfile >"$ETC/Caddyfile.new"
			if cmp -s "$ETC/Caddyfile.new" "$conf" && systemctl is-active --quiet caddy; then
				good "Caddy is already configured; no changes are required"
				HTTPS=yes
			elif allow "Write $conf and reload Caddy" "$again"; then
				if [ -f "$conf" ] && ! grep -q "Written by install.sh" "$conf"; then cp -p "$conf" "$ETC/Caddyfile.original"; fi
				rm -f "$ETC/Caddyfile.old"
				[ ! -f "$conf" ] || cp -p "$conf" "$ETC/Caddyfile.old"
				install -m 644 "$ETC/Caddyfile.new" "$conf"
				if caddy validate --config "$conf" --adapter caddyfile >>"$LOG" 2>&1 && systemctl reload-or-restart caddy >>"$LOG" 2>&1; then
					HTTPS=yes
				else
					put_back "$conf" "$ETC/Caddyfile.old"
					warn "Caddy did not accept the configuration; the previous file has been restored. Details are given in $LOG"
				fi
			fi
			rm -f "$ETC/Caddyfile.new" "$ETC/Caddyfile.old"
		fi
	fi
	if [ "$HTTPS" = yes ]; then good "Caddy will obtain a certificate for $DOMAIN upon the first request"; fi
	;;
caddy-existing)
	title "5. HTTPS via the existing Caddy"
	conf=/etc/caddy/Caddyfile
	part=/etc/caddy/orbita.caddy
	# Names of projects need on_demand_tls among the global options, which
	# only the owner of the Caddyfile can add.
	demand=no
	if [ -n "$APPS" ]; then
		if grep -q on_demand_tls "$conf"; then demand=yes; else
			warn "For projects on *.$APPS add to the global options of $conf: on_demand_tls { ask http://127.0.0.1:$PORT/hosting/ask } and repeat: $again"
		fi
	fi
	if [ "$DRY" = 1 ]; then
		allow "Write $part, add an import to $conf and reload Caddy (running sites continue to operate)" "$again" || true
	else
		caddy_site "$demand" >"$ETC/orbita.caddy.new"
		if cmp -s "$ETC/orbita.caddy.new" "$part" && grep -q "import $part" "$conf"; then
			good "Caddy is already configured; no changes are required"
			HTTPS=yes
		elif allow "Write $part, add an import to $conf and reload Caddy (running sites continue to operate)" "$again"; then
			rm -f "$ETC/orbita.caddy.old"
			cp -p "$conf" "$ETC/Caddyfile.old"
			[ ! -f "$part" ] || cp -p "$part" "$ETC/orbita.caddy.old"
			install -m 644 "$ETC/orbita.caddy.new" "$part"
			grep -q "import $part" "$conf" || printf '\nimport %s\n' "$part" >>"$conf"
			if caddy validate --config "$conf" --adapter caddyfile >>"$LOG" 2>&1 && systemctl reload caddy >>"$LOG" 2>&1; then
				created "$part"
				remember CADDY_IMPORT yes
				HTTPS=yes
				good "Orbita has been added to Caddy"
			else
				put_back "$conf" "$ETC/Caddyfile.old"
				put_back "$part" "$ETC/orbita.caddy.old"
				warn "Caddy did not accept the configuration; the previous files have been restored. Details are given in $LOG"
			fi
		fi
		rm -f "$ETC/orbita.caddy.new" "$ETC/orbita.caddy.old" "$ETC/Caddyfile.old"
	fi
	;;
nginx)
	title "5. HTTPS via nginx"
	site=/etc/nginx/conf.d/orbita.conf
	link=""
	if [ -d /etc/nginx/sites-available ]; then
		site=/etc/nginx/sites-available/orbita.conf
		link=/etc/nginx/sites-enabled/orbita.conf
	fi
	names="$DOMAIN${APPS:+ .$APPS}"
	question="Write $site and reload nginx (running sites continue to operate)"
	if [ "$DRY" = 1 ]; then
		allow "$question" "$again" || true
		if command -v certbot >/dev/null; then risky "Obtain a certificate from Let's Encrypt for $DOMAIN" certbot --nginx -d "$DOMAIN"; fi
	elif [ -f "$site" ] && grep -qF "server_name $names;" "$site" && grep -qF "proxy_pass http://127.0.0.1:$PORT;" "$site"; then
		# certbot keeps the certificate in this file: leave it alone.
		good "nginx is already configured; file $site is not modified"
		HTTPS=yes
	elif allow "$question" "$again"; then
		rm -f "$ETC/nginx.old"
		[ ! -f "$site" ] || cp -p "$site" "$ETC/nginx.old"
		cat >"$site" <<EOF
# Written by install.sh: Orbita at $DOMAIN.
server {
    listen 80;
    listen [::]:80;
    server_name $names;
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
		linked=0
		if [ -n "$link" ] && [ ! -e "$link" ]; then ln -s "$site" "$link"; linked=1; fi
		if nginx -t >>"$LOG" 2>&1 && systemctl reload nginx >>"$LOG" 2>&1; then
			created "$site"
			[ -z "$link" ] || created "$link"
			remember NGINX_SITE "$site"
			HTTPS=yes
			good "Orbita has been added to nginx"
		else
			put_back "$site" "$ETC/nginx.old"
			[ "$linked" = 0 ] || rm -f "$link"
			warn "nginx did not accept the configuration; the previous files have been restored. Details are given in $LOG"
		fi
		rm -f "$ETC/nginx.old"
	fi
	if [ "$HTTPS" = yes ] && ! grep -q ssl_certificate "$site"; then
		HTTPS=http
		if command -v certbot >/dev/null; then
			mail=(--register-unsafely-without-email)
			[ -z "$EMAIL" ] || mail=(-m "$EMAIL")
			if risky "Obtain a certificate from Let's Encrypt for $DOMAIN (certbot will modify the Orbita file in nginx)" certbot --nginx -d "$DOMAIN" --non-interactive --agree-tos "${mail[@]}" --redirect; then HTTPS=yes; fi
		else
			warn "certbot was not found: the certificate must be obtained separately (for example, apt-get install certbot python3-certbot-nginx)"
		fi
		[ -n "$APPS" ] && warn "Projects on *.$APPS require a certificate for each name; Caddy is the simplest means of obtaining them (see the README)"
	fi
	;;
none)
	if [ -n "$DOMAIN" ]; then
		title "5. HTTPS: configure the existing proxy"
		info "Direct $DOMAIN${APPS:+ and *.$APPS} to http://127.0.0.1:$PORT (without response buffering: the panel receives updates as a stream)."
		if [ "$WEB" = apache2 ] || [ "$WEB" = httpd ]; then
			info "For Apache (modules proxy, proxy_http, ssl):"
			cat <<EOF
    <VirtualHost *:443>
        ServerName $DOMAIN
        ProxyPreserveHost On
        ProxyPass / http://127.0.0.1:$PORT/ flushpackets=on timeout=3600
        ProxyPassReverse / http://127.0.0.1:$PORT/
        # SSLEngine on and the certificate paths, as for other sites of this server
    </VirtualHost>
EOF
		elif [ -n "$TRAEFIK" ]; then
			info "The proxy operates in container $TRAEFIK: the address 127.0.0.1 of the server is not accessible to it."
			info "Run the installation with --port and publish Main on the address of the Docker bridge, or connect the proxy to the host network."
		fi
	fi
	;;
esac

remember HTTPS "$HTTPS"

# The address and the project domain go to the settings of the cluster, so
# the panel, links and webhooks use them without further setup. An update
# leaves alone what may have been changed in the panel since.
if [ -n "$DOMAIN" ] && { [ -z "$EXISTING" ] || [ "$DOMAIN" != "$OLD_DOMAIN" ] || [ "$APPS" != "$OLD_APPS" ] || [ -n "$CLUSTER_NAME" ]; }; then
	set_args=(-server "http://127.0.0.1:$PORT" -public-url "https://$DOMAIN")
	[ -n "$APPS" ] && set_args+=(-apps "$APPS")
	[ -n "$CLUSTER_NAME" ] && set_args+=(-name "$CLUSTER_NAME")
	if [ "$DRY" = 1 ]; then
		printf '    %s$ orbita settings %s%s\n' "$D" "${set_args[*]}" "$N"
	else
		adm=$(sed -n 's/^CLUSTER_ADMIN_TOKEN=//p' "$ETC/main.env")
		if CLUSTER_ADMIN_TOKEN=$adm "$OPT/cluster" settings "${set_args[@]}" >>"$LOG" 2>&1; then
			good "The address https://$DOMAIN${APPS:+ and the project domain $APPS} has been written to the cluster settings"
		else
			warn "The cluster settings could not be saved (if two-step sign-in is enabled, the key is not accepted without a code); specify the address in the panel: “Settings → General”. Details are given in $LOG"
		fi
	fi
fi

# ---- 6. Firewall ----
if [ "$HTTPS" != no ] || { [ "$DRY" = 1 ] && [ "$PROXY" != none ]; }; then
	title "6. Firewall"
	case "$FW_KIND" in
	ufw)
		rules=$(ufw status)
		if grep -qE '^(Nginx|Apache|WWW) Full .*ALLOW|^80,443/tcp .*ALLOW' <<<"$rules" ||
			{ grep -qE '^80(/tcp)? .*ALLOW' <<<"$rules" && grep -qE '^443(/tcp)? .*ALLOW' <<<"$rules"; }; then
			good "ufw already permits HTTP/HTTPS"
		else
			risky "Permit incoming 80/tcp and 443/tcp in ufw (other rules remain unchanged)" sh -c 'ufw allow 80/tcp && ufw allow 443/tcp' || true
		fi
		;;
	firewalld)
		rules=$(firewall-cmd --list-services)
		if grep -qw https <<<"$rules" && grep -qwE 'http( |$)' <<<"$rules"; then
			good "firewalld already permits HTTP/HTTPS"
		else
			risky "Permit http and https in firewalld (permanently; applied without interrupting connections)" sh -c 'firewall-cmd --permanent --add-service=http --add-service=https && firewall-cmd --reload' || true
		fi
		;;
	custom)
		warn "The firewall is configured manually ($FW): the installer does not modify it. Open incoming 80/tcp and 443/tcp manually, for example:"
		info "  iptables -I INPUT -p tcp -m multiport --dports 80,443 -j ACCEPT"
		;;
	*) good "The firewall is not active; verify the rules of the provider (security group), if any" ;;
	esac
fi

# ---- 7. Agent on this server ----
if [ "$AGENT" = yes ]; then
	title "7. Agent on this server"
	name=$agent_name
	if [ "$DRY" = 1 ]; then
		if [ -f "$ETC/agent.env" ]; then
			info "Retain the previous key and data of agent $name"
		else
			info "Issue a device key for $name and start the agent"
		fi
	elif [ "$MODE" = native ] && [ -f "$ETC/agent.env" ] && systemctl is-active --quiet orbita-agent &&
		grep -qF "http://127.0.0.1:$PORT " /etc/systemd/system/orbita-agent.service; then
		good "The agent is already running and will be updated automatically once it is free of tasks"
	elif [ -n "$old_agent" ] &&
		[ "$(docker inspect -f '{{.State.Running}} {{.Image}} {{.HostConfig.NetworkMode}}' "$old_agent")" = \
		  "$(docker inspect -f 'true {{.Image}} container:{{.Id}}' orbita-main)" ]; then
		# Restarting an unchanged agent would interrupt active jobs and
		# leave its name reserved on the running Main until lease expiry.
		good "Agent $name is already running with the current Main"
	else
		if [ ! -f "$ETC/agent.env" ]; then
			tok=$(main_api action "{\"Action\":\"issue\",\"Name\":\"$name\"}" 2>>"$LOG" | sed -n 's/.*"Token":"\([^"]*\)".*/\1/p' || true)
			[ -n "$tok" ] || fail "Main did not issue a device key (device $name already exists or two-step sign-in is enabled). Connect the server using “Connect a device” in the panel"
			printf 'CLUSTER_WORKER_TOKEN=%s\n' "$tok" >"$ETC/agent.env"
			chmod 600 "$ETC/agent.env"
		fi
		remember AGENT_NAME "$name"
		if [ "$MODE" = docker ]; then
			docker_agent "$IMAGE" "$name"
			[ "$(docker inspect -f '{{.State.Running}}' orbita-agent)" = true ] || fail "the agent is not running. Verify docker logs orbita-agent"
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
Environment=ORBITA_ISOLATION=auto
ExecStart=$DATA/agent/bin/orbita worker -server http://127.0.0.1:$PORT -name $name -cpu max -memory-mib max
Restart=always
RestartSec=5
NoNewPrivileges=true
# The agent limits CPU and memory of the programs it runs.
Delegate=yes

[Install]
WantedBy=multi-user.target
EOF
			created /etc/systemd/system/orbita-agent.service
			# The agent runs from a folder it owns, so it can update itself.
			run mkdir -p "$DATA/agent/bin"
			run install -m 755 "$BUNDLE/bin/cluster" "$DATA/agent/bin/orbita"
			run chown -R orbita:orbita "$DATA/agent"
			run systemctl daemon-reload
			run systemctl enable orbita-agent
			run systemctl restart orbita-agent
		fi
		good "Agent $name has been started. Verify the connection on the Devices page"
	fi
fi

# ---- Result ----
title "Done"
if [ "$DRY" = 1 ]; then
	info "This was a dry run: no changes have been made. Omit --dry-run to install."
	exit 0
fi
if [ "$HTTPS" = yes ]; then
	info "Panel:   ${C}https://$DOMAIN${N}"
elif [ "$HTTPS" = http ]; then
	info "Panel:   ${C}http://$DOMAIN${N}  (without a certificate: do not enter the key until HTTPS is enabled)"
elif [ -n "$DOMAIN" ] && [ "$PROXY" = none ]; then
	info "The panel will be available at https://$DOMAIN once the proxy is configured; on the server: http://127.0.0.1:$PORT"
else
	info "The panel is accessible only from the server. Open a tunnel from the local computer:"
	info "  ssh -L $PORT:127.0.0.1:$PORT $(whoami)@<server address>    and then http://127.0.0.1:$PORT"
fi
info "Administrator key: sudo grep '^CLUSTER_ADMIN_TOKEN=' $ETC/main.env  (the value following “=”)"
info "Main log: $([ "$MODE" = docker ] && echo "docker logs -f orbita-main" || echo "journalctl -u orbita-main -f")"
info "Installation log: $LOG; removal: sudo ./install.sh --uninstall"
if [ -n "$EXISTING" ]; then
	[ -z "$BACKUP" ] || info "Copy of the state before the update: $BACKUP (contains keys; delete it after verifying correct operation)"
	info "Verify the devices, tasks and file downloads in the panel. Save a new backup in “Settings”."
else
	info "After sign-in, the initial configuration wizard will open. Download a backup in “Settings”."
fi
if [ ${#SKIPPED[@]} -gt 0 ]; then
	title "Skipped steps, to be performed when convenient"
	printf '  %s\n' "${SKIPPED[@]}"
fi
