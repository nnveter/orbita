# Stand for developing plugins

[Русская версия](README.ru.md)

Main, PostgreSQL and two agents in containers on one computer. The following are required: Docker with Compose 2 and the Orbita image: `docker image load -i cluster-amd64.tar` from the release bundle.

```sh
docker compose up -d --wait main agent-1 agent-2
docker compose run --rm ready          # marks the agents as trusted and shows the key
```

The panel is at http://127.0.0.1:18190. The last command shows the administrator key. Install a plugin like this:

```sh
export CLUSTER_SERVER=http://127.0.0.1:18190 CLUSTER_ADMIN_TOKEN=KEY
cluster plugin dev FOLDER -install
```

| Action | Command |
|---|---|
| Test the loss of an agent during work | `docker compose stop agent-2`, then `docker compose start agent-2` |
| Restart Main | `docker compose restart main`, then `docker compose restart agent-1 agent-2` |
| Log | `docker compose logs -f main agent-1 agent-2` |
| Stop and keep the data | `docker compose down` |
| Remove with data and keys | `docker compose down -v` |

- **Another image or port:** the variables `ORBITA_IMAGE` and `ORBITA_DEV_PORT`.
- **FFmpeg and other programs** are not in the image. Install them with the button on the plugin card: agents of the stand can install Alpine packages. After a container is recreated, the packages are installed again.
- **For development only.** The port is open only to this computer, but plugin code runs in containers as root.
