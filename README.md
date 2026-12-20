# Орбита 1.3

Открой [панель локального Main](http://127.0.0.1:18080) и введи значение после знака `=` из native/main.env. Для повторного запуска служит [start.cmd](native/start.cmd), для подключения этого Windows-ПК с выбором CPU, RAM и GPU — [windows-worker.cmd](native/windows-worker.cmd). Подробности и установка на VPS в [руководстве](native/README.md).

Готовый комплект для переноса — [orbita-1.3-amd64.zip](orbita-1.3-amd64.zip). Ключи и рабочая очередь в него не включены.

## Старый вариант с Tabernetes

Далее сохранены материалы для браузерного эксперимента. Для работы Орбиты они не нужны. Установку для него проводи на отдельной машине, так как установщик меняет конфигурацию Docker и K3s.

На VPS работает один кластер K3s. Устройство открывает страницу по HTTPS и само устанавливает WebSocket. Вкладка становится временным узлом. Управление задачами остаётся у администратора через SSH и `sudo k3s kubectl`.

## 1. Подготовить VPS

Для первых 10–50 лёгких задач я бы взял отдельную виртуальную машину с 2 vCPU, 4 ГБ RAM и 25 ГБ SSD. Нужен Linux x86-64 с systemd, поддержкой сетевых пространств имён, мостов и loop-устройств. Подойдёт, например, Ubuntu 24.04 на KVM.

**Не запускай установщик на машине с рабочими контейнерами.** При первой установке K3s он отключает Docker и containerd. Также он заменяет настройки K3s, меняет сетевую конфигурацию и добавляет запись в /etc/fstab. При повторном деплое rsync синхронизирует /opt/tabernetes с удалением лишних файлов.

1. Замени `tabs.example.com` своим доменом. Направь DNS-запись A на VPS. Добавляй AAAA только при рабочем IPv6.
2. До установки в сетевом экране провайдера разреши входящие TCP 80 и 443, SSH только для администратора. Закрой остальные входящие подключения из интернета, включая 8000, 6443 и порты kubelet, для IPv4 и IPv6. Агент по умолчанию слушает порт 8000 на всех интерфейсах.
3. Проверь доступ по SSH. Штатный деплой требует, чтобы удалённая учётная запись могла вызвать sudo без запроса пароля. На VPS нужны sudo, rsync, curl и iptables. Установи [Caddy 2.8+](https://caddyserver.com/docs/install) на хосте.

## 2. Развернуть кластер

На компьютере администратора в Linux x86-64 или WSL2 с [Nix](https://nixos.org/download/) выполни команды ниже. Замени admin и домен. В WSL проверь доступ по SSH из той же оболочки.

```bash
ssh admin@tabs.example.com 'sudo -n true && uname -m'
DEMO=no SEEDS=0 MAX_NODES=50 MAX_NODES_PER_ADDRESS=10 ZONE=Europe/Moscow \
  nix --extra-experimental-features 'nix-command flakes' run \
  github:fzakaria/tabernetes#deploy -- admin@tabs.example.com https://tabs.example.com
scp tab-job.yaml admin@tabs.example.com:~/
```

Для scp перейди в каталог с tab-job.yaml. При первом запуске DEMO=no оставляет вкладки свободными. Если демо уже установлено, этот флаг сам по себе старые поды не удалит. SEEDS=0 отключает дополнительные браузеры на VPS. Лимит 10 действует на общий внешний IP, например на весь домашний Wi-Fi.

## 3. Закрыть страницу паролем

На VPS выполни `caddy hash-password`, задай длинный уникальный пароль. В /etc/caddy/Caddyfile добавь блок со своим доменом и хешем вместо HASH. На чистом сервере этим блоком можно заменить стандартную приветственную страницу.

```caddyfile
tabs.example.com {
    basic_auth {
        worker HASH
    }
    reverse_proxy 127.0.0.1:8000 {
        header_up -Authorization
    }
}
```

```bash
sudo caddy validate --config /etc/caddy/Caddyfile
sudo systemctl enable --now caddy
sudo systemctl reload caddy
sudo systemctl is-active k3s tabernetes caddy
sudo k3s kubectl get runtimeclass tab
curl -sS -o /dev/null -w '%{http_code}\n' https://tabs.example.com/join
```

Дождись выдачи сертификата. Без пароля ожидается HTTP 401. С другого устройства проверь, что http://tabs.example.com:8000 недоступен. Пароль открывает доступ к участию в вычислениях, выдавай его только доверенным пользователям. Вход на сайт не даёт прав kubectl.

## 4. Поставить задачу и подключить устройство

На VPS из домашней папки запусти пример один раз.

```bash
sudo k3s kubectl create -f tab-job.yaml
sudo k3s kubectl get pods -l job-name=tab-sum -o wide -w
```

Пока свободных вкладок нет, ожидается Pending. Открой `https://tabs.example.com/join` с телефона или ПК и введи логин worker и пароль. Держи вкладку активной. В столбце NODE должно появиться имя узла браузера. После Completed останови наблюдение клавишами Ctrl+C и, пока вкладка открыта, прочитай результат.

```bash
sudo k3s kubectl get nodes -o wide
sudo k3s kubectl get job tab-sum
sudo k3s kubectl logs job/tab-sum
```

Ожидаются aarch64 и sum=50005000. Job удалится через час после завершения. Для немедленного повтора удали только тестовую задачу командой `sudo k3s kubectl delete job tab-sum` и создай её заново. При проблемах проверь `sudo k3s kubectl describe pods -l job-name=tab-sum` и `sudo journalctl -u tabernetes -n 80 --no-pager`.

## 5. Спланировать нагрузку

Автор измерил около 825 МБ на сервере без вкладок и около 10 МБ на узел с лёгким Alpine. При подключении 307 узлов на сервере с 2 CPU и 8 ГБ во время запуска 80 узлов в минуту CPU был занят на 43%. Одновременную тяжёлую работу всех узлов автор не измерял. Агент перестаёт принимать новые узлы при доступной памяти менее 1 ГиБ. Учитывай также кэш образов, логи и нагрузку от прокси. Проверяй `free -h`, `df -h /` и `top` во время своей задачи.

Одна вкладка вмещает один под с одним контейнером linux/arm64, одним виртуальным CPU и 128–256 МиБ гостевой памяти. В тесте с гостем 128 МиБ вкладка потребляла около 214 МБ на устройстве. Первая загрузка общих компонентов составляет около 5 МБ. Файлы образа и сетевой обмен добавят трафик через VPS.

Для отдельных расчётов используй Job. Для постоянной очереди запускай по обработчику на каждую вкладку через DaemonSet по образцу examples/everywhere.yaml. Храни задания и результаты на VPS. Выдавай задание на ограниченное время и принимай повторный результат по тому же ID только один раз. После потери вкладки расчёт может начаться заново. Не передавай секреты в браузер. По умолчанию под вкладки может обращаться к другим подам, выход в интернет ограничен.

Основано на [архитектуре и замерах](https://github.com/fzakaria/tabernetes/blob/main/docs/design.md), [установщике](https://github.com/fzakaria/tabernetes/blob/main/deploy/setup.sh), [скрипте деплоя](https://github.com/fzakaria/tabernetes/blob/main/nix/deploy.nix), [примере DaemonSet](https://github.com/fzakaria/tabernetes/blob/main/examples/everywhere.yaml), документации [Caddy](https://caddyserver.com/docs/caddyfile/directives/basic_auth) и [Kubernetes Job](https://kubernetes.io/docs/concepts/workloads/controllers/job/).
