# Стенд для разработки плагинов

[English](README.md)

Main, PostgreSQL и два агента в контейнерах на одном компьютере. Нужен Docker с Compose 2 и образ Орбиты: `docker image load -i cluster-amd64.tar` из комплекта выпуска.

```sh
docker compose up -d --wait main agent-1 agent-2
docker compose run --rm ready          # отмечает агентов доверенными и показывает ключ
```

Панель: http://127.0.0.1:18190. Ключ администратора показывает последняя команда. Плагин ставится так:

```sh
export CLUSTER_SERVER=http://127.0.0.1:18190 CLUSTER_ADMIN_TOKEN=КЛЮЧ
cluster plugin dev ПАПКА -install
```

| Действие | Команда |
|---|---|
| Проверить потерю агента во время работы | `docker compose stop agent-2`, затем `docker compose start agent-2` |
| Перезапустить Main | `docker compose restart main`, затем `docker compose restart agent-1 agent-2` |
| Журнал | `docker compose logs -f main agent-1 agent-2` |
| Остановить, данные сохраняются | `docker compose down` |
| Удалить вместе с данными и ключами | `docker compose down -v` |

- **Другой образ или порт:** переменные `ORBITA_IMAGE` и `ORBITA_DEV_PORT`.
- **FFmpeg и другие программы** в образ не входят. Поставьте их кнопкой в карточке плагина: агенты стенда умеют устанавливать пакеты Alpine. После пересоздания контейнера пакеты ставятся заново.
- **Только для разработки.** Порт открыт лишь этому компьютеру, но код плагинов выполняется в контейнерах с правами root.
