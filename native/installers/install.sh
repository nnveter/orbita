#!/bin/sh
# Агент Орбиты. Сценарий содержит ключ: не передавайте его посторонним.
# Повторный запуск обновляет установку, "remove" в конце удаляет агент.
set -eu
umask 077
KEY=@KEY@
BASE=@BASE@
DIR="${ORBITA_AGENT_HOME:-$HOME/.orbita-agent}"
say() { printf '%s\n' "$*"; }
fail() { say "$*" >&2; exit 1; }
get() {
  if command -v curl >/dev/null 2>&1; then curl -fsSL -H "Authorization: Bearer $KEY" "$1" -o "$2"
  elif command -v wget >/dev/null 2>&1; then wget -q --header="Authorization: Bearer $KEY" "$1" -O "$2"
  else fail "Требуется curl или wget"; fi
}
case "$(uname -s)" in
  Darwin) OS=darwin;;
  Linux) OS=linux; case "${PREFIX:-}" in *com.termux*) OS=android;; esac;;
  *) fail "Система $(uname -s) не поддерживается";;
esac
case "$(uname -m)" in x86_64|amd64) ARCH=amd64;; aarch64|arm64) ARCH=arm64;; *) fail "Процессор $(uname -m) не поддерживается";; esac
[ "$OS-$ARCH" != android-amd64 ] || fail "Требуется устройство с 64-битным процессором ARM"

# A new agent on Linux isolates and limits the programs it runs. One that was
# installed before keeps its ways: its tasks may rely on them.
SAFE=
if [ "$OS" = linux ] && { [ ! -f "$DIR/run.sh" ] || [ -f "$DIR/safe.sh" ]; }; then SAFE=yes; fi
mkdir -p "$DIR"
# The same file stops the agent before an update and removes it later.
cat >"$DIR/uninstall.sh" <<'ORBITA'
#!/bin/sh
# Останавливает агент и убирает автозапуск. Данные кластера остаются.
DIR=$(cd "$(dirname "$0")" && pwd)
case "$(uname -s)" in
Darwin)
  launchctl bootout "gui/$(id -u)/org.orbita.agent" 2>/dev/null
  rm -f "$HOME/Library/LaunchAgents/org.orbita.agent.plist";;
*)
  if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
    if [ "$(id -u)" = 0 ]; then
      systemctl disable --now orbita-agent-user 2>/dev/null; rm -f /etc/systemd/system/orbita-agent-user.service; systemctl daemon-reload
    else
      systemctl --user disable --now orbita-agent 2>/dev/null; rm -f "$HOME/.config/systemd/user/orbita-agent.service"; systemctl --user daemon-reload 2>/dev/null
    fi
  fi
  if command -v crontab >/dev/null 2>&1 && crontab -l 2>/dev/null | grep -qF "$DIR/start.sh"; then
    crontab -l 2>/dev/null | grep -vF "$DIR/start.sh" | crontab -
  fi
  [ -z "${PREFIX:-}" ] || rm -f "$HOME/.termux/boot/orbita";;
esac
if [ -f "$DIR/pid" ]; then
  P=$(cat "$DIR/pid"); rm -f "$DIR/pid"
  kill "$P" 2>/dev/null && for i in 1 2 3 4 5 6 7 8 9 10; do kill -0 "$P" 2>/dev/null || break; sleep 1; done
  kill -9 "$P" 2>/dev/null
fi
rm -f "$DIR/run.sh" "$DIR/start.sh" "$DIR/agent" "$DIR/agent.trial" "$DIR/agent.prev"
[ "${1:-}" = quiet ] || echo "Агент удалён вместе с ключом. Журнал: $DIR"
exit 0
ORBITA
if [ "${1:-}" = remove ]; then sh "$DIR/uninstall.sh"; exit 0; fi

say "Загрузка агента ($OS, $ARCH)..."
get "$BASE/agent/$OS-$ARCH" "$DIR/agent.new" || fail "Не удалось загрузить агент с $BASE"
chmod 700 "$DIR/agent.new"
"$DIR/agent.new" version >/dev/null 2>&1 || fail "Загруженный агент не запускается на этом устройстве"
sh "$DIR/uninstall.sh" quiet
mv "$DIR/agent.new" "$DIR/agent"
cat >"$DIR/run.sh" <<'ORBITA'
#!/bin/sh
export CLUSTER_WORKER_TOKEN=@KEY@
[ ! -f "$(dirname "$0")/safe.sh" ] || . "$(dirname "$0")/safe.sh"
exec "$(dirname "$0")/agent" @ARGS@
ORBITA
rm -f "$DIR/safe.sh"
if [ -n "$SAFE" ]; then
  echo 'export ORBITA_ISOLATION=auto' >"$DIR/safe.sh"
  # The home of root is closed to the separate user of the tasks.
  [ "$(id -u)" != 0 ] || echo 'export ORBITA_WORK_DIR="${ORBITA_WORK_DIR:-/var/lib/orbita-agent}"' >>"$DIR/safe.sh"
fi
chmod 700 "$DIR/run.sh"
# Where nothing starts programs again, a loop does.
cat >"$DIR/start.sh" <<'ORBITA'
#!/bin/sh
DIR=$(cd "$(dirname "$0")" && pwd)
[ -z "${PREFIX:-}" ] || termux-wake-lock 2>/dev/null
trap 'kill "$A" 2>/dev/null; exit 0' TERM INT
while :; do
  [ "$(wc -c <"$DIR/agent.log" 2>/dev/null || echo 0)" -lt 5242880 ] || mv "$DIR/agent.log" "$DIR/agent.log.1"
  sh "$DIR/run.sh" >>"$DIR/agent.log" 2>&1 &
  A=$!
  wait "$A"
  sleep 5
done
ORBITA
chmod 700 "$DIR/start.sh"
loop() {
  if command -v setsid >/dev/null 2>&1; then setsid sh "$DIR/start.sh" >/dev/null 2>&1 </dev/null &
  else nohup sh "$DIR/start.sh" >/dev/null 2>&1 </dev/null & fi
  echo $! >"$DIR/pid"
}

case "$OS" in
darwin)
  mkdir -p "$HOME/Library/LaunchAgents"
  PLIST="$HOME/Library/LaunchAgents/org.orbita.agent.plist"
  cat >"$PLIST" <<PLISTFILE
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>org.orbita.agent</string>
<key>ProgramArguments</key><array><string>/bin/sh</string><string>$DIR/run.sh</string></array>
<key>EnvironmentVariables</key><dict><key>PATH</key><string>/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string></dict>
<key>RunAtLoad</key><true/><key>KeepAlive</key><true/>
<key>StandardOutPath</key><string>$DIR/agent.log</string><key>StandardErrorPath</key><string>$DIR/agent.log</string>
</dict></plist>
PLISTFILE
  # The previous agent may still be leaving.
  for i in 1 2 3 4 5 6; do
    launchctl bootstrap "gui/$(id -u)" "$PLIST" 2>/dev/null && break
    [ "$i" != 6 ] || fail "launchd не принял службу. Запуск вручную: sh $DIR/run.sh"
    sleep 1
  done
  say "Готово: агент работает и запускается при входе в систему. Журнал: $DIR/agent.log";;
android)
  loop
  mkdir -p "$HOME/.termux/boot"
  printf '#!/data/data/com.termux/files/usr/bin/sh\nsh "%s/start.sh" >/dev/null 2>&1 &\necho $! >"%s/pid"\n' "$DIR" "$DIR" >"$HOME/.termux/boot/orbita"
  chmod 700 "$HOME/.termux/boot/orbita"
  say "Готово: агент работает в фоне. Журнал: $DIR/agent.log"
  say "Для запуска вместе с телефоном установите приложение Termux:Boot и откройте его один раз.";;
linux)
  if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
    if [ "$(id -u)" = 0 ]; then UNIT=/etc/systemd/system/orbita-agent-user.service; WANT=multi-user.target
    else UNIT="$HOME/.config/systemd/user/orbita-agent.service"; WANT=default.target; mkdir -p "$HOME/.config/systemd/user"; fi
    cat >"$UNIT" <<UNITFILE
[Unit]
Description=Orbita agent
After=network-online.target

[Service]
Environment="HOME=$HOME"
ExecStart=/bin/sh "$DIR/run.sh"
Restart=always
RestartSec=5
${SAFE:+Delegate=yes}

[Install]
WantedBy=$WANT
UNITFILE
    if [ "$(id -u)" = 0 ]; then
      systemctl daemon-reload; systemctl enable --now orbita-agent-user
      say "Готово: агент работает и запускается вместе с системой. Журнал: journalctl -u orbita-agent-user"
    elif systemctl --user daemon-reload 2>/dev/null; then
      systemctl --user enable --now orbita-agent
      loginctl enable-linger "$(id -un)" 2>/dev/null || say "Агент остановится после выхода из системы. Для постоянной работы выполните: sudo loginctl enable-linger $(id -un)"
      say "Готово: агент работает и запускается вместе с системой. Журнал: journalctl --user -u orbita-agent"
    else
      rm -f "$UNIT"; loop
      say "Готово: агент работает в фоне до перезагрузки: служба пользователя systemd недоступна. Журнал: $DIR/agent.log"
    fi
  else
    loop
    if command -v crontab >/dev/null 2>&1 && { crontab -l 2>/dev/null; echo "@reboot sh $DIR/start.sh >/dev/null 2>&1 & echo \$! >$DIR/pid"; } | crontab - 2>/dev/null; then
      say "Готово: агент работает в фоне и запускается вместе с системой (cron). Журнал: $DIR/agent.log"
    else
      say "Готово: агент работает в фоне до перезагрузки: systemd и cron не найдены. Журнал: $DIR/agent.log"
    fi
  fi;;
esac
say "Удаление: sh $DIR/uninstall.sh"
