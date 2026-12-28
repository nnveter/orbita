# Orbita: guide

[Русская версия](README.ru.md)

How to install and run Orbita. [Overview and screenshots](https://github.com/nnveter/orbita#screenshots) · [Prebuilt bundle v1.14.0](https://github.com/nnveter/orbita/releases/tag/v1.14.0)

## Contents

- [1. Overview](#1-overview)
- [2. Installation](#2-installation)
  - [2.1. Requirements](#21-requirements)
  - [2.2. Local start on Windows](#22-local-start-on-windows)
  - [2.3. Main on a server](#23-main-on-a-server)
  - [2.4. Connecting devices](#24-connecting-devices)
  - [2.5. Device settings](#25-device-settings)
  - [2.6. PostgreSQL and moving from JSON](#26-postgresql-and-moving-from-json)
  - [2.7. Standby Main and gateways](#27-standby-main-and-gateways)
- [3. Web panel](#3-web-panel)
  - [3.1. Language](#31-language)
- [4. Distributed computing](#4-distributed-computing)
  - [4.1. Creating a task](#41-creating-a-task)
  - [4.2. Running programs](#42-running-programs)
  - [4.3. Distribution and scheduling](#43-distribution-and-scheduling)
  - [4.4. Dependencies, schedules and labels](#44-dependencies-schedules-and-labels)
  - [4.5. Notifications](#45-notifications)
  - [4.6. Output files](#46-output-files)
  - [4.7. Repeating slow parts](#47-repeating-slow-parts)
  - [4.8. Data exchange between parts](#48-data-exchange-between-parts)
  - [4.9. Templates and parameters](#49-templates-and-parameters)
  - [4.10. Chains of stages](#410-chains-of-stages)
  - [4.11. Descriptions in YAML and JSON](#411-descriptions-in-yaml-and-json)
  - [4.12. Progress, logs and checkpoints](#412-progress-logs-and-checkpoints)
  - [4.13. Splitting work with a program](#413-splitting-work-with-a-program)
  - [4.14. Distributed video processing](#414-distributed-video-processing)
  - [4.15. Plugins](#415-plugins)
- [5. Distributed storage](#5-distributed-storage)
  - [5.1. How the storage works](#51-how-the-storage-works)
  - [5.2. Working with files](#52-working-with-files)
  - [5.3. Storage devices and external buckets](#53-storage-devices-and-external-buckets)
  - [5.4. S3 and the network drive](#54-s3-and-the-network-drive)
  - [5.5. Command line](#55-command-line)
  - [5.6. Folder sync](#56-folder-sync)
  - [5.7. File life cycle](#57-file-life-cycle)
  - [5.8. Locations](#58-locations)
  - [5.9. Storage folders inside a task](#59-storage-folders-inside-a-task)
- [6. Hosting sites and apps](#6-hosting-sites-and-apps)
  - [6.1. Projects](#61-projects)
  - [6.2. Addresses and domains](#62-addresses-and-domains)
  - [6.3. Placement of copies](#63-placement-of-copies)
  - [6.4. Databases and permanent disks](#64-databases-and-permanent-disks)
  - [6.5. Docker Compose](#65-docker-compose)
  - [6.6. Gradual release](#66-gradual-release)
- [7. Users and limits](#7-users-and-limits)
  - [7.1. Roles and permissions](#71-roles-and-permissions)
- [8. Programming interfaces](#8-programming-interfaces)
  - [8.1. Command line](#81-command-line)
  - [8.2. Python SDK](#82-python-sdk)
  - [8.3. HTTP API of the panel](#83-http-api-of-the-panel)
  - [8.4. GA4GH TES](#84-ga4gh-tes)
- [9. Reference](#9-reference)
  - [9.1. cluster main](#91-cluster-main)
  - [9.2. cluster worker](#92-cluster-worker)
  - [9.3. cluster submit](#93-cluster-submit)
  - [9.4. Environment variables](#94-environment-variables)
  - [9.5. cluster gateway](#95-cluster-gateway)
- [10. Operation](#10-operation)
  - [10.1. Maintenance](#101-maintenance)
  - [10.2. Backups](#102-backups)
  - [10.3. Monitoring](#103-monitoring)
  - [10.4. Reliability](#104-reliability)
- [11. Security](#11-security)
- [12. Limitations](#12-limitations)
- [13. Comparison with other systems](#13-comparison-with-other-systems)
- [14. Development](#14-development)
  - [14.1. Building and tests](#141-building-and-tests)
  - [14.2. Structure of the source](#142-structure-of-the-source)
  - [14.3. Third-party components](#143-third-party-components)
  - [14.4. Translations](#144-translations)

---

## 1. Overview

Orbita joins computers into a cluster for distributed computing, storing data and hosting web projects. The system has two components built into one executable, `cluster`:

- **Main** runs the task queue and the storage catalogue, serves the panel and the API and proxies requests to sites. It keeps the encryption key, task results, logs and a temporary storage buffer. When Main is relocated, [all of this data](#102-backups) must be taken into account.
- **An agent** is a program on a connected device (Windows, Linux, macOS or a Docker container). The agent opens outgoing connections to Main itself; therefore, devices require no incoming ports and may be behind NAT.

```
                          ┌──────────────────────────────┐
   browser, CLI, SDK ───▶ │ Main                         │ ◀─── visitors of sites
   GA4GH TES              │  queue, scheduler            │
                          │  storage metadata            │
                          │  proxy, panel, API           │
                          └──────▲─────────▲─────────▲───┘
                 outgoing        │         │         │
                 connections     │         │         │
                          ┌──────┴──┐ ┌────┴────┐ ┌──┴──────┐
                          │ agent   │ │ agent   │ │ agent   │
                          │ tasks   │ │ pieces  │ │ copies  │
                          │         │ │ of files│ │ of sites│
                          └─────────┘ └─────────┘ └─────────┘
```

**Terms.**

| Term | Meaning |
|---|---|
| Device | A connected agent with a name and a key |
| Physical computer | A group of agents that run on one computer; found by the hardware identifier |
| Task | A unit of work: a run of a program, container, WebAssembly module or built-in operation |
| Distributed task, part | A task split into independent runs (parts) whose results are merged |
| Storage file, piece | A file split into pieces at line ends; each piece is kept on several computers |
| Project | A site, application or container hosted on devices that permit hosting |
| User | An invited account with limits of its own |

The panel, messages and commands are available in English and Russian, see [Language](#31-language).

## 2. Installation

### 2.1. Requirements

All commands of this guide are run from the folder with `install.sh` and `start.cmd`. In the [ZIP archive of the release](https://github.com/nnveter/orbita/releases/download/v1.14.0/orbita-1.14.0-amd64.zip) it is the root of the unpacked bundle. In a Git clone, it is the `native` folder, where [the bundle must first be built](#141-building-and-tests).

| Component | Requirements |
|---|---|
| Main | Linux x86-64 or Windows; to run in Docker, Docker with Compose v2. For public access, a domain and a reverse proxy with HTTPS (Caddy is recommended) |
| Database | PostgreSQL 17: Docker Compose starts it together with Main, otherwise a separate empty database is required. Main does not start without a database |
| Agent | Windows x64, macOS (Apple Silicon and Intel), Linux x86-64 and ARM64, Android (64-bit; the application for Android 8 or newer, or Termux) or a Docker container. Custom code requires its runtimes (python, node and so on); a GPU requires the video card driver; container tasks and projects require Docker |
| Building from source | Go 1.26.12; Docker to build the image; the Android SDK and a JDK for the Android application |

The prebuilt bundle has `bin/cluster.exe` (Windows), `bin/cluster` (Linux), agents for macOS, Linux ARM64 and Android (`bin/cluster-*`), the Android application `bin/orbita.apk` and the Docker image `bin/cluster-amd64.tar` (`local/cluster-node:1.14.0`). The first start with Compose requires access to the image `postgres:17-alpine` or a local copy of it. The PostgreSQL image is downloaded separately.

### 2.2. Local start on Windows

1. Install Docker Desktop and start it in the Linux containers mode; unpack the bundle to a separate folder.
2. Run `start.cmd`. The first time, the script loads the image from `bin/cluster-amd64.tar`, creates keys and passwords and starts PostgreSQL, Main and the agent `Docker-PC` (1 CPU, 512 MiB).
3. Open the panel at <http://127.0.0.1:18080> and enter the administrator key: the value after the first `=` sign in the file `main.env`.
4. To connect the computer itself as a device, run `windows-worker.cmd`: pressing Enter allocates to the agent all processors and all memory except for a reserve of 2 GiB.
5. The script `stop.cmd` stops the containers. The PostgreSQL state is in the volume `orbita_pgdata`, local files of Main in `orbita_queue`, data of the agent in `orbita_agentdata`. The volumes and all `*.env` files must be retained during updates.

**Verification.** The page <http://127.0.0.1:18080/healthz> must show the version of Main and the database type `PostgreSQL`. In the panel, open **Devices** and make sure that `Docker-PC` is online. Select **New task → Check the cluster → Quick → Run**. The card of the finished task must show a value close to 3.14159.

Without the interactive dialog:

```powershell
powershell.exe -NoProfile -File .\local.ps1
powershell.exe -NoProfile -File .\windows-worker.ps1 -CPU 8 -MemoryMiB 16384 -Examples -GPU
```

### 2.3. Main on a server

The following are required: Linux x86-64 with systemd or Docker (Compose v2) and SSH access; for HTTPS, a domain that points to the server.

Copy the bundle to the server (without local `*.env` files) and run the installation wizard:

```bash
sudo ./install.sh --dry-run      # only show the plan and the commands
sudo ./install.sh                # install
```

The wizard uses the language of the locale; `--lang en` or `--lang ru` selects it explicitly. Initially, it makes no changes: it determines the system, Docker and running compose projects, the processes on ports 80 and 443 (nginx, Caddy, Apache, a proxy in a container), the firewall (ufw, firewalld, custom iptables/nftables rules) and any earlier installation. It then proposes a plan:

- **Main** is a systemd service or a separate compose project `orbita`; it listens only on `127.0.0.1` (by default the first free port from 18080). Other containers and projects are not affected.
- **PostgreSQL** starts automatically in the Docker mode. To use an existing database, specify `--database-env FILE` at the first installation or when migrating from JSON. Subsequently, the wizard uses the saved file. Main keeps its state only in PostgreSQL; therefore, with systemd `--database-env` is required.
- **HTTPS** is a new Caddy if ports 80 and 443 are free; a separate file in nginx (verified with `nginx -t`, with a certificate from certbot if it is installed), or a separate file with an `import` in an existing Caddy. If the ports are occupied by another proxy, the wizard does not modify it.
- **Firewall**: only 80/tcp and 443/tcp are opened in ufw or firewalld; SSH rules and others do not change, and the firewall is neither enabled nor disabled. The wizard does not modify custom iptables/nftables rules but displays the command.
- **An agent on the server** is optional.

Each step that can interrupt work (reloading the web server, changing the firewall, installing packages) is confirmed separately with `y` or `n`. The question precedes the change: a skipped step changes nothing, and its command is included in the final list. In the absence of a terminal, such steps are skipped.

Repeated execution updates the installation while retaining keys and data. The restart of Main is confirmed at the very beginning, and if the restart is declined, nothing changes; without a terminal `--restart` is required. Before an update the keys, the program and the state (a PostgreSQL dump or `jobs.json`) are copied to `/var/backups/orbita`, and the previous image receives the tag `local/cluster-node:previous`. Earlier nginx files with certbot certificates and settings changed in the panel are not overwritten. The copies contain keys and are not deleted automatically.

`sudo ./install.sh --uninstall` removes the components added by the installer; if the stopping of the services is skipped, nothing is removed (the data remains, whereas `--purge` also deletes it; the 80/443 permissions in the firewall are retained because other sites may use them).

Options to run without questions: `--mode docker|native`, `--domain`, `--apps` (the project domain), `--proxy caddy|nginx|none`, `--agent yes|no`, `--port`, `--email`, `--yes`. If the file does not start after unpacking, use `sudo bash install.sh`. The administrator key is saved to `/etc/orbita/main.env`, the installation log to `/var/log/orbita-install.log`.

The wizard writes the name (`--name`), the public address and the project domain to the cluster settings, so that links, the connection of devices and GitHub webhooks are operational immediately. An agent installed on the server runs from its own folder and is updated automatically. After the first sign-in, the configuration wizard of the panel offers to verify the other settings and to save a backup of the encryption key.

### 2.4. Connecting devices

The **Connect a device** button opens a dialog: first the name, resources and permissions, then the system. The system can be changed and the settings revisited: the key remains the same. An agent is installed with one command, no manual download is required: the command receives from Main a script prepared for this device. Running the command again updates the agent:

- **Windows**: one command for the command prompt (cmd) and PowerShell. The agent is installed to `%LOCALAPPDATA%\OrbitaAgent`, runs in the background without a window, starts at system sign-in and is restarted after a failure; administrator rights are not required. To remove: `powershell -ExecutionPolicy Bypass -Command "& (Join-Path ([Environment]::GetFolderPath('LocalApplicationData')) OrbitaAgent\uninstall.ps1)"`;
- **macOS**: a command for the Terminal; the agent starts at system sign-in (LaunchAgent);
- **Linux**: a command for bash or sh, `curl` or `wget` is sufficient. The agent becomes a systemd service (a system one for root, a user one otherwise), without systemd it is started by cron. To remove on macOS, Linux and in Termux: `sh ~/.orbita-agent/uninstall.sh`;
- **Android, the application**: scan the QR code with the phone's camera. A page of Main provides `orbita.apk` and passes the address and the key to the application. The agent runs in the background, starts together with the phone and is updated automatically;
- **Android, Termux**: a command for [Termux](https://f-droid.org/packages/com.termux/) from F-Droid. The agent runs in the background and starts together with the phone if Termux:Boot is installed. Disable battery saving for Termux;
- **Docker**: a command for bash and a command for cmd or PowerShell. The image `orbita-agent` is built on the device from the agent that Main provides (x86-64 and ARM64), and it is therefore not necessary to copy the bundle. The data is in a volume, and the direct exchange port 8791 is published if it is free. The container is called `orbita-agent-NAME`, to remove it: `docker rm -f orbita-agent-NAME`. The removal command for each system is shown in a separate block when a device is connected and on the device card;
- **Browser**: an extension for Chrome, Edge, Yandex Browser, Opera and Brave (Chromium 116 or newer) on a computer. Extract the archive to a permanent folder and load it on the page `chrome://extensions` in the developer mode. The address of Main and the key are already inside, and the extension receives access only to this Main.

**The Android application** requires Android 8 and a 64-bit ARM processor. Before connecting it shows the address of the cluster, the limits and the permissions; Main must be available over HTTPS. If code is allowed, it runs programs for Android and `sh` scripts; the application has no Python and Node.js, select Termux for them. The application is built for an old API level (28), since Android would otherwise not permit the agent to update itself; Play Protect may therefore display a warning. The QR code and the link contain the device key and must not be disclosed to third parties. If the combined length of the name and the address of Main exceeds the capacity of a QR code, the panel offers a link.

**An agent in a browser** works while the browser is open and runs WebAssembly modules, [scripts in JavaScript](#conversion-to-webassembly), text search and the computation of π. Other code, containers, sites, the video card and data storage are not available to it: such tasks are assigned to other devices. Clicking the icon displays the status and the limits and permits the agent to be enabled or disabled. The name and the limits cannot be changed in the extension: the limits are specified upon connection and in the device settings in the panel. As with an ordinary agent, "All resources" provides all processors and memory except 10% (2 GiB at most); one WebAssembly task can have up to 4 GiB. If the rule "Only encrypted disks" is on, only text search is assigned to the browser. The extension does not update itself: download it again after Main is updated.

**Shared token.** The option "Several devices" issues one token for any number of agents, up to 1000: the same installer, command or extension runs on each. The agent selects its name itself (`-name auto`: the computer name and a random tail) and keeps it in the working folder (in a browser, in the data of the extension). After the first connection the name belongs to the token, and another token cannot take it. The token is shown once. Revoking it on the **Devices** page immediately disconnects all agents using it; an individual device cannot be revoked, and separate keys should therefore be issued for untrusted computers.

The option "Offer all resources" starts the agent with `-cpu max -memory-mib max`. Separate options allow the GPU (`-gpu`), uploaded code (`-allow-code`), hosting (`-allow-hosting`) and containers (`-allow-docker`). Main provides agent executables at `/agent/SYSTEM-PROCESSOR` (`windows-amd64`, `linux-amd64`, `linux-arm64`, `darwin-arm64`, `darwin-amd64`, `android-arm64`), the application at `/agent/android-apk` and the extension at `/agent/browser`, only with an administrator or device key.

**What agents can do.** Main itself enforces the limits of video memory, storage and number of tasks, labels, pausing and user access; therefore, they work for agents of any kind.

| Capability | Windows | Linux | macOS | Docker | Android | Browser |
|---|---|---|---|---|---|---|
| WebAssembly, text search, computing π | yes | yes | yes | yes | yes | yes |
| Programs and scripts | yes | yes | yes | yes | yes, Python and Node.js in Termux | no |
| [Scripts in WebAssembly](#conversion-to-webassembly) without permission for code | yes | yes | yes | yes | yes | JavaScript |
| Hosting, storage, direct exchange, Mesh | yes | yes | yes | yes | yes | no |
| Docker containers | yes | yes | yes | no | no | no |
| NVIDIA video card | yes | yes | no | yes, `--gpus all` | no | no |
| AMD, Intel video card | yes | yes | yes, computers with Intel | on Linux: `--device /dev/dri`, for ROCm also `/dev/kfd` | no | no |
| Apple video card | no | no | yes | no | no | no |
| Load measured together with programs | yes | yes | yes | yes | yes | tasks only |
| Disk encryption check | BitLocker | LUKS | FileVault | no | yes | no |
| Update | automatically | automatically | automatically | by repeating the command | automatically | manually |
| Installation with one command | cmd, PowerShell | bash, sh | bash, zsh | bash, cmd | Termux; the application by QR code | no, an extension |

An example of a manual start:

```powershell
$env:CLUSTER_WORKER_TOKEN = Read-Host 'Device key'
.\cluster.exe worker -server https://cluster.example.com -name Home-PC -cpu max -memory-mib max -allow-code
```

```bash
docker load -i bin/cluster-amd64.tar
docker run -d --name orbita-worker --restart unless-stopped --cpus=8 --memory=16g --memory-swap=16g \
  --read-only --tmpfs /tmp:exec,size=2g -v orbita-worker-data:/data -v /etc/machine-id:/etc/host-machine-id:ro \
  --cap-drop=ALL --security-opt=no-new-privileges --env-file worker.env \
  local/cluster-node:1.14.0 worker -server https://cluster.example.com -name Linux-PC -cpu 8 -memory-mib 16384
```

If Main runs on the same computer without Docker, the agent container reaches it at `http://host.docker.internal:PORT`; unencrypted HTTP is allowed only for addresses of this computer (`127.0.0.1`, `localhost`, `host.docker.internal`).

To replace a key, revoke the current one on the Devices page and issue a new one with the same name.

### 2.5. Device settings

The **Settings** tab of a device card (Devices, click a row) has all settings of the device: accepting tasks, user access, storing data, resources, capabilities and labels. The agent does not restart; changes take effect within several seconds:

- CPU, memory and disk within the resources of the device;
- disk space for the storage (a part of the total disk space): if it is reduced, stored data is retained and new data is not written;
- video memory for tasks: with a limit, tasks that take a whole video card are not assigned to the device;
- the number of concurrent tasks; without a value, the CPU and memory limit it. Running tasks are not interrupted when the limit is reduced;
- custom code, hosting and the video card can be disabled and enabled again, but only if they were permitted when the agent was started;
- device labels to restrict where tasks run;
- the physical computer: a common name for agents of one computer if it was not detected. The panel gathers two or more online agents of one computer into a group ("Group 1", "Group 2" or the name given here) and marks it with a tag. A group is managed as a whole: pausing, user access, storage, name, labels and capabilities change at once for all its online agents;
- the location: the physical site of the device ([5.8](#58-locations));
- trusted device: only such devices receive the secrets of tasks and projects, plugin programs without a container and the gateway role; removing the mark moves projects with secrets, revoking the key clears the mark;
- when the device works: days and hours, minutes without the keyboard and the mouse, not during full-screen programs, a temperature limit, on phones also mains power and Wi-Fi. Outside these conditions, no new tasks are assigned; if so configured, running tasks are also interrupted;
- reading the program profiles again.

The device card shows the programs found with their versions, sensors, video cards and the results of the speed test. Unavailable readings are listed with a reason: Windows does not provide the CPU temperature without a driver, idle time and full screen are not visible in a container, and macOS has no temperature. If a rule requires an unavailable indicator, the device accepts no new tasks, and the panel states the reason.

The **Launch settings** button restores the command line options. The **User access** switch opens the device to tasks and projects of invited users.

**Disk.** Disk space is scheduled in the same manner as CPU and memory. The agent keeps temporary files, builds, the code cache and parts of the storage in its working folder (`-work-dir`) and offers the cluster the free space of that disk except a reserve (10% of the volume, 20 GiB at most); `-disk-mib` sets the amount. For large volumes of data, the working folder should be placed on a disk of sufficient capacity: `-work-dir D:\orbita`.

### 2.6. PostgreSQL and moving from JSON

**Updating from 1.7, 1.8, 1.9, 1.9.1, 1.10.0, 1.10.1, 1.11.0, 1.11.1, 1.12.0, 1.12.1, 1.12.2, 1.13.0 or 1.13.1 to 1.14.0**

The format of PostgreSQL tables and storage files does not change, new sections are added to the state at the first write. Lists of result files are moved to a separate table `orbita_outputs`: after a return to an earlier version, the files remain in the storage but are not shown for tasks.

1. Save a [backup](#102-backups) and the `*.env` files. Await the completion of active tasks. Verify the SHA-256 and unpack the [1.14.0 bundle](https://github.com/nnveter/orbita/releases/tag/v1.14.0) to a new folder.
2. **Linux with the installer.** From the new folder run `sudo bash install.sh --dry-run`, then `sudo bash install.sh` and confirm the update. Without a terminal: `sudo bash install.sh --yes --restart`.
   **Linux, a service without PostgreSQL.** Main 1.14.0 operates only with a database. Create an empty one and add `--database-env FILE` to both commands, where the file has the single line `ORBITA_DATABASE_URL=postgresql://…`. The state is moved from `jobs.json`, the file itself remains in place.
   **Windows with Docker Desktop.** Copy all previous `*.env` files to the new folder, including `postgres.env` and `database.env`, keep the Compose volumes and run `start.cmd`.
3. Verify the version of Main at `/healthz`, the connection of agents and the download of a test file. Agents with automatic updates are updated automatically when they are free of tasks.

Earlier agents operate with Main 1.14.0; however, the accounting of space after a restart, the number of the storage folder and the reopening of the exchange port were corrected in the agent itself, and the agents should therefore also be updated. Those that run in containers are updated with the image. Tasks with new features (preparation, checkpoints, storage folders, several video cards, secrets) require agents 1.9, and stages in Go, with npm libraries and with conversion to WebAssembly require agents 1.14; the plan states this as the reason. New permissions are not enabled automatically: the owner sets trust, folders for synchronisation, rules and locations. An agent with the old flag `-gpu` offers one video card as before; `-gpus` adds the other cards and other manufacturers.

The Linux installer keeps the previous program, keys and state in `/var/backups/orbita`. If Main 1.14.0 does not start, it restores the previous version and the local agent, and the reason remains in `/var/log/orbita-install.log`. The installer does not replace a more recent version with an older bundle. It does not handle a Main in the `-ha` mode: update the controllers manually, the standby ones first and the current leader last.

**Reverting to 1.12.0, 1.12.1, 1.12.2, 1.13.0 and 1.13.1.** Finish or cancel chains with HTTP requests, approvals and nested chains, and tasks with actions by system and conversion to WebAssembly: the previous Main does not know them and will not open templates that use them. If `ORBITA_MASTER_KEY` is set, give it up first ([section 11](#11-security)). Then stop Main 1.14.0 and start the previous one with the same database. Agents 1.14 accept only signed updates, so install the previous version on them manually; they also work with the previous Main as they are.

**Reverting to 1.11.0 and 1.11.1.** Finish or cancel plugin tasks, stop Main 1.14.0 and start the previous one with the same database. It deletes the saved access of plugins to files and unfinished package installations, and plugins that use features of 1.12 (conditions in `environment.tools`, `params_file`, `variants`) will not work: the versions designed for 1.11 must be restored.

**Reverting to 1.10.0 and 1.10.1.** Finish or cancel the tasks of [plugins](https://github.com/nnveter/orbita/blob/v1.14.0/docs/plugins.md): the earlier Main does not know their restrictions. Then stop Main 1.14.0 and start the previous one with the same database. The other data remains, but the records of installed plugins, their settings and GitHub connections are deleted at the first write.

**Reverting to 1.9.1.** The data format has not changed: stop Main 1.14.0 and start the previous one with the same database. Wait until video runs with automatic part length (`segment=0`) finish or set the length: 1.9.1 accepts values from 2 seconds.

**Reverting to 1.9.** Tasks, files, projects, secrets and users remain. The first write of 1.9 erases the limits from the "Limits" section, the numbers of storage folders and the records of parts of unfinished chains with splitting; therefore, await their completion. Before reverting, disconnect the S3 buckets shown as folders: 1.9 does not know about them, their files would remain in the list without contents, and the connection settings would be erased. 1.9 writes nothing to the buckets themselves, the objects in them remain.

**Reverting to 1.8.** Stop Main 1.14.0 and start the previous one with the same state: tasks, files, projects and users remain. The first write of 1.8 erases what it does not know: templates, chains, secrets, rules, databases and disks, locations. Therefore, first save a backup from the panel, delete the schedules of templates and stop the containers of managed databases in the panel; their volumes remain on the device. To return to the more recent version with all data, restore that backup.

Update from 1.6 with this same bundle. No automatic reversion to it is provided. The database format changes when version 1.5 or earlier is updated: reversion requires a backup and an empty schema.

**Connecting PostgreSQL**

In Docker Compose the database `orbita` works in a separate internal network, port 5432 is not published. The role of the application owns this database and has no superuser rights. The start script creates passwords in `postgres.env` once and the connection string of Main in `database.env`. On a server they are in `/etc/orbita`, on Windows next to `local.ps1`. These files must be stored together with the other secrets of the installation and excluded from archives intended for distribution.

For an external PostgreSQL, set aside a separate database and a role that may create tables and indexes in the working schema. Only one Main at a time works with a schema. When Main is started directly, `ORBITA_DATABASE_URL` must be defined only in its environment. For the installer, prepare a file with one line that only the administrator can read. Replace the example data with actual values and encode special characters of the password according to the rules of URLs.

```dotenv
ORBITA_DATABASE_URL=postgresql://orbita:PASSWORD@db.example.org:5432/orbita?sslmode=verify-full
```

```bash
sudo ./install.sh --mode native --database-env /root/orbita-postgres.env
```

For a remote server, configure trust in the PostgreSQL certificate. Main maintains the connection to the database all the time. If the session is lost, the process exits to read the catalogue anew after a restart. Docker Compose and systemd restart it automatically. Without a connection string, Main does not start and reports the reason; the file `jobs.json` of an earlier installation is transferred to the database at the first start. Removing Orbita with `--uninstall --purge` affects its local volumes. An external database remains.

**Moving from JSON when updating from 1.4 to 1.5**

Save a [backup](#102-backups), the configuration and the `*.env` files. Make sure there are copies of the data itself on the devices. Await the completion of active tasks. Unpack the new bundle to a separate folder. Keep the existing volumes and the Compose project name `orbita`. It is not necessary to remove the previous installation.

- **Linux with the installer**. From the new bundle run `sudo ./install.sh --dry-run`, then `sudo ./install.sh`. The wizard uses the previous mode and port. Confirm the restart of Main in the terminal; if the restart is declined, the installation remains unchanged. In Docker the wizard starts PostgreSQL and reconnects the agent it installed with the same name, key and volume. For systemd give `--database-env /root/orbita-postgres.env` in both commands: without a database the installer stops before it changes anything.
- **Windows with Docker Desktop**. Copy the previous `main.env` and `local.env` to the new folder. PostgreSQL can be prepared in advance with `powershell -File .\local.ps1 -PrepareDatabase` while the previous Main continues to operate. Run `start.cmd` from the new bundle. If the agent key is kept, it is not necessary to disable two-step sign-in. For later restarts, use `stop.cmd` and then `start.cmd` of version 1.5.
- **Manual start**. Stop the old Main. Start the new one with the same `-state` path and a connection to an empty database.

At the first start with an empty database Main creates the tables and moves the state, including the encryption key, in one transaction. With a large catalogue, monitor the log of Main until the import is completed. If the installer has stopped waiting, check the log first. The request `GET /healthz` returns the version of Main and the type of storage without signing in.

Verify the list of devices, tasks and files in the panel and download a test file. Save a new backup. After the migration Main reads the state from PostgreSQL. The original `jobs.json` remains in place and is no longer updated. Keep the marker `jobs.json.postgres`, which protects from an accidental start with an outdated JSON. Version 1.4 does not check this marker, and it is therefore dangerous to start it with the old file after the migration.

Since version 1.6 tasks are kept in a separate table `orbita_jobs`. Main moves them itself at the first start. After that, earlier versions cannot open the database and terminate with an error; a backup should therefore be downloaded before the update, as reversion requires both the backup and an empty schema.

### 2.7. Standby Main and gateways

These modes are available since version 1.8 and are still experimental. They can be enabled independently. An ordinary installation with one Main requires no extra options.

```text
Panel, CLI, agents ──► gateway A or B ──► active Main ──► PostgreSQL
                             │                 │                ▲
                             │           shared files           │
                             │                 │                │
                             │           standby Main ──────────┘
                             ├──► tunnels of running sites
                             └──► storage devices and relays
```

#### Setting up two controllers

1. Save a backup of the database and the state folder. Stop the previous Main before the first switch. Prepare one writable PostgreSQL and one shared folder for all controllers. The folder must support atomic renaming. Both processes must have access to the same files, including the buffer, inputs, results, logs and markers next to `-state`. For an installation in Docker this means a shared volume available on both machines.
2. Assign to each Main the same `ORBITA_DATABASE_URL`, `CLUSTER_ADMIN_TOKEN`, network settings, domains and, if used, the shared `CLUSTER_WORKER_TOKEN`. Create a separate key with `cluster key`. Pass it as `CLUSTER_GATEWAY_TOKEN` to both Mains and only to trusted gateways. Run the controllers under a service manager that restarts them after a failure.
3. On each server run the command below. Place a separate HTTPS proxy in front of each controller. The example uses the internal addresses `https://main-a.example.net` and `https://main-b.example.net`. On one computer give them different ports.

```sh
cluster main -ha -listen 127.0.0.1:8080 -state /srv/orbita/shared/jobs.json
```

The first process to lock the schema becomes the leader. A standby process waits for the lock and does not open its HTTP port yet; therefore, a check of the leader through `/healthz` does not tell whether the standby is alive. After it loses the PostgreSQL session, the former leader rejects new requests and exits. When it acquires the lock, the next process reads the state from the database anew. A standby process survives a restart and a temporary outage of PostgreSQL. The leader always exits when it loses the session; therefore, a service manager is required.

The time to switch depends on the failure. After the leader process exits, the standby Main starts to answer in about 1–3 seconds. If the leader's server is without power, frozen or cut off from the database, PostgreSQL releases the lock after 10 seconds of silence, and the switch takes 10–13 seconds. This requires PostgreSQL 14 or newer. A direct connection to the database is required: connection pools in the transaction mode are not supported. The clocks of the servers must be synchronised, or the timeouts of restored tasks will shift.

**Without a shared folder.** With `-state-mirror` (or `ORBITA_STATE_MIRROR=on`) every controller has a `-state` folder of its own, and the standby Main copies the files of the leader every two seconds: results, logs, certificates, the storage buffer. Set the option on all controllers together with `-ha` and `-url`; the controllers must be able to reach each other's addresses, over HTTPS between computers. Tasks and settings are in PostgreSQL and are not lost when the leader changes; of the files, those created in the last seconds before a failure may be missing. A controller that has never copied the files does not take over. Files the new leader does not have stay in `jobs.json.mirror-old` for a week.

**Standby PostgreSQL.** Name several servers in `ORBITA_DATABASE_URL`: `postgresql://orbita:PASSWORD@db-a:5432,db-b:5432/orbita?sslmode=verify-full&target_session_attrs=read-write`. Main connects to the one that accepts writes. PostgreSQL itself maintains the copy: enable synchronous replication (`synchronous_standby_names`), otherwise the last confirmed changes may not reach the copy. Leave the promotion to Patroni or a managed database: two servers must never accept writes at the same time.

Each 5 seconds the leader updates the file `jobs.json.controller.sign` in the shared folder. If a standby Main does not observe these changes for one and a half minutes, it records in the log that the folder is not shared and does not assume control.

The `-ha` mode creates the tables `orbita_ha_identity` and `orbita_ha_claims` and the file `jobs.json.controller`. Keep it with the shared volume. The identity check prevents a start with another folder or with other administrator and shared keys. To change these keys, stop all controllers, create a backup, update the keys on all nodes, set the previous key in `CLUSTER_ADMIN_TOKEN_OLD` for the first start ([section 11](#11-security)) and clear only the identity row with `DELETE FROM orbita_ha_identity` in the working schema. The Main whose shared volume has been verified must be started first.

Main saves an assignment to the database before it distributes the work. A new leader allows the former agent session 45 seconds to confirm work already assigned. New tasks can be assigned immediately. As before, an agent ends its computations after a long loss of contact. A run may be repeated after a timeout or a failure while the result was being written. External operations of a task must allow a repeat. Changing the leader does not duplicate PostgreSQL itself, the shared volume and the load balancer. Ensure their availability separately.

#### Starting gateways

**On a device of the cluster.** Open the device card and click **Designate as a gateway** (or **Network → Add a gateway**), then enter a domain. No further data entry is required: the device receives the key and the addresses of controllers from Main, opens ports 80 and 443, and obtains and renews a Let's Encrypt certificate for its domain, for confirmed domains and for subdomains of projects, while hosting agents connect to it automatically. The window shows the state of four steps (the DNS record, ports, certificate, access from the internet) and suggests what is missing. The owner of the domain creates the DNS record; Main checks it each 20 seconds and only then requests a certificate.

A device with Windows, Linux or macOS is suitable if it has a public address (or ports 80 and 443 are forwarded on the router) and the ports are free. If an agent on Linux does not run as root, the panel displays a command that permits it to use these ports. For an agent in a container ports 80 and 443 are published separately. Decrypted requests of the visitors of all sites pass through a gateway, therefore only a device marked as a **Trusted device** can become one. Gateways created before this rule keep working, and the panel displays a warning. A gateway receives only the certificates of projects and of its own domain. The gateway key operates only together with the device key and its domain. One device serves one domain. Gateways on devices obtain certificates through Main: it stores them in encrypted form in the folder `jobs.json.certificates` next to the state, and a copy is located in the subfolder `gateway` of the agent's working folder.

**Several gateways for one site.** For a project domain the panel offers A records for all running gateways simultaneously. The gateway used by a visitor is determined by DNS; if one gateway does not respond, the browser contacts another. A single certificate of the domain is shared by all gateways: any of them obtains it, the others receive it in its issued form, and each of them responds to the Let's Encrypt verification. If a record for one of the gateways is missing, the domains page of the project shows it. Create the same records `*.domain` for subdomains of projects: the values are in **Settings → Hosting**. Gateways started by the script on a separate server obtain certificates through Caddy independently and are not included in these recommendations.

**On a separate server without an agent.** In the panel: **Network → Add a gateway → A separate server without an agent**. Enter a name and a domain, download the ready script and run it with `sudo` on a Linux server with systemd. The addresses of Main are filled in automatically. The script downloads the program from Main, creates a service and configures HTTPS with Caddy if port 443 is free. Each gateway has its own key, which can be revoked. Hosting agents learn the gateway address from Main and connect themselves, `ORBITA_GATEWAYS` is not required. A gateway also learns about new controllers from Main if they were started with `-url`.

**Manually:**

On each gateway, define only `CLUSTER_GATEWAY_TOKEN` for communication with the controllers. For a single Main one address in the list is sufficient. HTTPS is supported, and HTTP on the same computer. The gateway itself selects an available controller. The addresses of controllers must lead directly to them, not back to the gateway. The proxy in front of Main is required to serve only its own name: the gateway passes the name requested by the visitor in a separate header together with its key.

```sh
cluster gateway -listen 127.0.0.1:8081 -controllers https://main-a.example.net,https://main-b.example.net -stale 2m
```

Point the public name of the cluster to one or several gateways through an HTTPS proxy that supports HTTP/1.1 Upgrade, WebSocket and long requests. For several gateways, use load balancing with the check `GET /gateway/health`: code 200 denotes that the routes of sites are valid, and the field `Controller` indicates the presence of a controller. Set `ORBITA_TRUSTED_PROXIES` for each link. A gateway requires access to `POST /gateway/routes` and `POST /gateway/file` on the controllers. Restrict these paths to the addresses of the gateways. On the gateways themselves the path `/gateway/tunnel` must be open to agents.

- **Sites.** On hosting devices set `ORBITA_GATEWAYS=https://gw-a.example.net,https://gw-b.example.net` and start them with `-allow-hosting`. Each agent with copies of sites opens outgoing tunnels to each gateway. A visitor reaches a copy through a gateway. The rules of the project apply, including passwords, IP restrictions and headers. The rate limit is counted separately on each gateway. Visits through gateways are included in the project statistics, scaling by load and the time before sleep. In the absence of a tunnel, the request is forwarded to Main if it is available.
- **Main fails.** A gateway updates its routes about once a second and keeps them in memory. If all controllers are lost, running sites can work through tunnels until `-stale` passes since the last update. New access restrictions do not apply during this time. After that the gateway answers 503. A restarted gateway requires an available controller. There may be a short break during a switch while agents register their copies with the new leader. A gateway does not repeat commands already sent during a switch.
- **Files.** When one file is downloaded through a temporary link `/storage/download`, the gateway receives a permission and a key for each part separately. With [the exchange enabled](#exchange-between-agents) it reads encrypted parts from devices directly or through a relay and passes them to the visitor immediately. The last 64 KiB of a part leave only after the SHA-256 check; therefore, a damaged part breaks the download off instead of finishing it. The gateway's disk is not used. If a device becomes unavailable in the middle of a part, the remainder is transferred through Main. Reading from the middle of a part is also performed through Main, as it cannot be verified separately. Uploads, archives of folders, S3 and WebDAV pass through a controller. A link to one file is signed with the cluster key and remains valid when the leader changes; a download already started waits for the new controller. Links to folders and sets of files are kept in the memory of Main, create them again after the leader changes.

The controllers and gateways are shown on the **Overview** and in the **Network** section, which has a diagram of connections: visitors, gateways, control nodes, devices and the direct exchange between them. A change of the leader, the loss of a gateway or of the last standby Main and closed ports are recorded in the **Activity log** and reported in notifications.

To test it, start a long task through a gateway. On a test installation stop the leader process. Await the message `controller elected` on the standby server and `active controller` in the gateway log. Verify the same task ID and the number of runs on the agent. To test a site without Main, make sure that the agent has a tunnel to the gateway and open the site through it while both controllers are off.

## 3. Web panel

The panel is updated in real time from a stream of events.

| Section | Contents |
|---|---|
| Overview | Figures with charts of 20 minutes, events that need attention, CPU load of devices, the state of the network, running and recent tasks |
| Tasks | The tabs "Tasks" (a list, a card with progress, attempts, log and result files), "Chains", "Automation" (schedules and event rules), "Projects" (history and comparison of runs), "Secrets" |
| Hosting | Projects and a page for each: versions, traffic, logs, domains, variables, disks and secrets, gradual release, rules, schedule; databases and persistent disks |
| Storage | Files with search and preview, folder synchronisation and retention rules, access and connections (drive, S3, links), placement of data and locations |
| Plugins | Installed plugins and their pages, installation from GitHub and ZIP, permissions, versions, user access, GitHub connections |
| Devices | Load, resources and capabilities of each device, groups of agents of one computer, keys; a device card with the tabs "State" and "Settings" |
| Users | Accounts, use of limits, invitations |
| Activity log | Actions of the administrator and rejected sign-ins (`jobs.json.audit.log`) |
| Network | A diagram of cluster connections, data sent in 24 hours, exchange between devices, gateways and control nodes |
| Settings | The tabs "General", "Storage", "Hosting", "Security", "Limits", "System"; changes on different tabs are saved with one button |

Only the permitted sections and the "My access" tab are available to an invited user. Keyboard shortcuts: N for a new task, / for search, 1–9 for sections, ? for help, Esc to close a panel.

### 3.1. Language

The panel opens in the language of the browser. If no translation exists for that language, English is used. The globe button on the sign-in page and at the bottom of the menu changes the language; the choice is kept in this browser.

Messages of Main and agents are translated when they are shown; therefore, the same log or error is readable for people with different languages. Names, files and output of programs are never translated. The built-in templates exist in each language: `orbita-images` is in Russian, `orbita-images-en` in English.

Commands and logs of the program follow the language of the system, and `ORBITA_LANG=en` or `ORBITA_LANG=ru` selects it explicitly. On Main the same variable sets the language of its log, of notifications and of the folders Main creates, such as `Backups`. The installer writes it for new clusters; without it they remain in Russian, as in earlier versions. An API client receives messages in the language of the `Accept-Language` header, without it in Russian.

A translation consists of a single file, see [14.4](#144-translations).

## 4. Distributed computing

### 4.1. Creating a task

The **New task** page has four ways to create work. All of them produce the same description; a task can therefore be started in the form, continued in YAML and saved as a template.

- **Quick start** is a form for one task.
- **Templates** are ready descriptions with questions ([4.9](#49-templates-and-parameters)).
- **Builder** is a diagram of a chain of stages ([4.10](#410-chains-of-stages)).
- **Configuration** is YAML or JSON text checked line by line ([4.11](#411-descriptions-in-yaml-and-json)).

An unfinished form is saved in the browser and restored after the page is refreshed; values of secrets and files attached from the computer are not in the draft. A **trial run** runs the program on one file, part or set of parameters, **Check** runs nothing.

In the quick start, the action is selected first:

| Action | How it runs |
|---|---|
| Run a program | One run. Input data: none, text or the result of another task |
| Process a large file | A file or folder from the storage is split at line ends; each part is a separate run. For logs, CSV, JSONL |
| Process each file | A run for each whole file of a folder: images, video, documents. Finished files are collected in one folder |
| Try combinations | A run for each line of a list, number of a range or combination of several parameters. The parameters are passed in the variables `PARAM_NAME` |
| Find text | Counts lines or matches in storage files or in pasted text |
| Check the cluster | Distributed computation of π |

**The program** is typed directly into the form ([eight languages](#languages-and-source-files)), uploaded as a file (`.py`, `.js`, `.sh`, `.ps1`, `.exe`, a `.wasm` module, a zip archive of a project with a launch command), taken from a GitHub repository (branch, tag or commit), given as a container image from a registry or selected from the programs described by the owner of the device. The data is passed to stdin; it can also be inserted into the command as arguments: `{input}` is the whole line, `{1}`, `{2}` are its columns (separated by a tab, semicolon, comma or space), for example `python main.py --lr {1} --batch {2}`.

**Files next to the program** (a model, table or scene) are taken from the storage or from the computer: a script opens them by name, in a container they are in `/input`, for the rest the folder is in `CLUSTER_FILES`. A device keeps them in its cache; therefore, a hundred runs download a file once. The value `requirements.txt` in the field of libraries installs the dependencies of the project archive.

**Results** of several runs are added up, joined in order, collected into a JSON list or a CSV table with parameters, or remain separate tasks. **Resources** are selected from predefined sizes or specified exactly; for a video card, the amount of video memory is specified, and several tasks then share one card. Without the amount a task takes the whole card.

On the right is the plan, which Main creates by the same rules as at launch: how many runs there will be, on which devices, and why the others do not fit. Below are the device and labels, schedule, priority, retries, environment variables, result folder and notification. If **Continue if individual runs fail** is on, the result is assembled from the successful runs, and the **Repeat failed runs** button runs only the rest. The form offers complete examples: shrink images, compress video, try parameters and others. The **Change** button on a task card opens the form with the same parameters and code.

### 4.2. Running programs

A program reads its input from stdin and writes the result to stdout; stderr is included in the result. The output of a program with a single run is shown on the task card in real time.

The program has the variables:

| Variable | Value |
|---|---|
| `CLUSTER_PART`, `CLUSTER_TASK` | Number of the part and identifier of the task |
| `CLUSTER_CPU`, `CLUSTER_MEMORY_MIB` | Resources given |
| `CLUSTER_TMP` | Temporary folder of the run |
| `CLUSTER_OUTPUT` | Folder for output files (`/output` in a container) |
| `CLUSTER_WASM` | `1` if the program [runs in WebAssembly](#conversion-to-webassembly) |
| `CLUSTER_TRIAL` | `1` in a trial run |
| `PARAM_NAME` | Value of a parameter of a template or sweep |
| `CLUSTER_PROGRESS` | File to which the program appends JSON lines about its progress ([4.12](#412-progress-logs-and-checkpoints)) |
| `CLUSTER_CHECKPOINTS`, `CLUSTER_RESTORE` | Folder for new checkpoints and the folder with the latest ready one |
| `CLUSTER_MOUNTS`, `CLUSTER_MOUNT` | Folder with attached storage folders and the first of them ([5.9](#59-storage-folders-inside-a-task)) |
| `CLUSTER_STREAMS`, `CLUSTER_STREAM` | Addresses of files read by ranges: JSON "name: address" and the first of them ([4.13](#413-splitting-work-with-a-program)) |
| `CLUSTER_PARAMS` | JSON file with all template parameters except secrets. It appears with `environment: {params_file: true}` and replaces the variables `PARAM_*`; therefore, the limit of 64 variables does not apply to parameters. Up to 256 KiB; agent 1.12 is required |
| `CLUSTER_FILES_MAP` | JSON file with paths and addresses of attached files by their ID ([4.13](#413-splitting-work-with-a-program)) |
| `CLUSTER_PART_ID` | Persistent identifier of a part of a manifest |
| `CLUSTER_GPU_MIB` | Share of video memory of the run |
| `CLUSTER_GPU_VENDOR`, `CLUSTER_GPU_NAMES`, `CLUSTER_GPU_BUS`, `CLUSTER_GPU_INDEX` | Maker, models (separated by `;`), PCI addresses and numbers of the video cards given |
| `CUDA_VISIBLE_DEVICES`, `ROCR_VISIBLE_DEVICES` or `HIP_VISIBLE_DEVICES`, `ZE_AFFINITY_MASK` | Cards given, for CUDA, ROCm and oneAPI |
| `CLUSTER_MESH_URL`, `CLUSTER_MESH_TOKEN`, `CLUSTER_PARTS` | Data exchange between parts ([4.8](#48-data-exchange-between-parts)) |

#### Program sources

| Source | YAML field | Conditions |
|---|---|---|
| Code from the editor | `code`, `language`, `files` | An agent with `-allow-code` and the interpreter installed, or [conversion to WebAssembly](#conversion-to-webassembly) |
| File or project archive | `file`, `command` | An agent with `-allow-code`. An archive needs a command, for example `python -m app.main`; it runs in the folder of the unpacked project |
| GitHub repository | `git`, `command` | The same; the exact commit is saved in the task |
| WebAssembly module | `file` with the extension `.wasm` | Any agent, including the browser extension |
| Container image | `image`, `args` | An agent with `-allow-docker` and `-allow-code` |
| Program of a device | `profile` | A profile described by the owner of the device |

The agent unpacks a project once for all parts. An image is pulled from a registry at the first run and is executed with the limits `--cpus`, `--memory` and a number of processes.

**Programs of a device (profiles)** are described by its owner in JSON and connected with `-profiles`:

```json
{
  "forecast": { "Command": "C:/Python314/python.exe", "Args": ["-I", "D:/jobs/forecast.py"] }
}
```

#### Languages and source files

| Language | `language` | File | Executed by |
|---|---|---|---|
| Python | `py` | `main.py` | `python3` or `python`; a version is set by the requirement `python>=3.12` |
| JavaScript | `js` | `main.js` | Node.js |
| TypeScript | `ts` | `main.ts` | Node.js 22.6 or newer; types are removed without checking |
| Shell | `sh` | `main.sh` | `sh`; on Windows if it is installed, for example with Git |
| PowerShell | `ps1` | `main.ps1` | The newest installed version: `pwsh`, or on Windows without it Windows PowerShell 5.1. A version is set by the requirement `powershell>=7` |
| Go | `go` | `main.go` | Built on the device, once for each version of the code |
| Ruby | `rb` | `main.rb` | `ruby` |
| PHP | `php` | `main.php` | `php` |

Only devices with the required interpreter receive a task; the plan states why the others do not. An uploaded `.ps1` file on Windows is run by Windows PowerShell.

**Source files.** A program may consist of several files (up to 100). They are listed in `files` and are available by the usual rules of the language: `import util`, `require('./lib/util')`, `require_relative`. A larger project is uploaded as an archive.

**Libraries** are listed in the field `environment.packages`: as in pip for Python (`numpy pandas==2.2.*`), as in npm for JavaScript and TypeScript (`lodash sharp@^0.33`). They are installed on a device once for each list.

#### Actions by system

One task may perform different actions depending on the operating system of the device. The action given in the program itself is the main one; the list `systems` replaces it on devices with the systems `linux`, `windows`, `darwin` and `android`.

```yaml
program:
  language: sh
  code: uname -a
  systems:
    - os: windows
      language: ps1
      code: Get-ComputerInfo -Property OsName, OsVersion
    - {os: darwin, command: sh main.sh --short}      # the same code, another command
    - {os: android, profile: device-info}            # also image with args
```

The input, files, resources and the way results are joined are common to all actions. A device that cannot perform the action of its system does not receive the task: the main action is not run instead. Checkpoints are not supported together with `systems`.

#### Conversion to WebAssembly

With the field `convert: wasm`, code in JavaScript and Python also runs on devices that cannot start it in the usual way: programs are not allowed there, or the interpreter is not installed. A device with an interpreter still uses it, which is faster.

| Device | JavaScript | Python |
|---|---|---|
| Agent on Windows, Linux, macOS, Android without `-allow-code` | yes | yes |
| Browser extension | a single file, without attached files and the result folder | no |

The code is not rewritten: an interpreter, QuickJS 0.19 or CPython 3.14, is started in an isolated environment. QuickJS is part of Main; CPython (14 MB) is downloaded by Main from GitHub at the first use and checked against its checksum. Without internet access, the file is placed next to the state of Main manually; its name and address are given in the error message.

A program sees its source files, the files next to the program and the folder `CLUSTER_OUTPUT`; writing does not change the original data. The network, starting other programs, threads, pip and npm libraries, the video card, storage folders and checkpoints are not available. JavaScript has the modules `fs`, `path`, `os`, `util`, `assert`, `readline`, `buffer` and `process`. The variable `CLUSTER_WASM=1` indicates this mode. Python takes a few seconds to start, and longer at the first start on a device.

**WASI modules of your own** receive only stdin and stdout. Linear memory is limited to 4096 MiB and to the budget of the task. An example in Go is provided in `examples/sum`.

#### Video cards

The flag `-gpus` offers video cards of NVIDIA, AMD, Intel, Apple and other manufacturers: numbers separated by commas, names of manufacturers (`-gpus amd,intel`), `discrete` (discrete cards only) or `all`; the old `-gpu` is the same as `-gpus 0`. The agent writes the numbers of the cards to its log at start: NVIDIA cards are listed first. A task occupies an entire card or specifies an amount of video memory, and then several tasks share one card. Several cards, a model and a card number can be requested. Only the assigned cards are visible to a program: the agent sets the variables of CUDA, ROCm and oneAPI and passes only the assigned devices to a container. The scheduler accounts for video memory, but the driver does not limit the program: it learns its share from `CLUSTER_GPU_MIB` and must observe it itself.

**Video card manufacturer.** A task names the manufacturers whose cards its program works with: "Maker of the video card" in the form, `gpu: {vendors: [amd, intel]}` in YAML, `cluster submit -gpu-vendor amd,intel` in the CLI. The values are `nvidia`, `amd`, `intel`, `apple`, `qualcomm`, `moore` or `any`. If no manufacturer is specified, the task receives NVIDIA as before: such programs are usually written for CUDA. Tasks specifying a card model are an exception: any manufacturer is suitable for them. A run with several cards receives cards of one manufacturer, discrete ones before integrated ones. The program determines the assigned card from `CLUSTER_GPU_VENDOR`.

### 4.3. Distribution and scheduling

- Parts of a distributed task run on any suitable devices; the group limits the number of parts running concurrently. The number of parts is limited by the size of the queue; a storage file is split into 512 parts at most (the value can be changed), a large file into larger parts.
- Main distributes work by priority (from −10 to 10); with equal priority the task with the fewest running parts receives resources first.
- A failed attempt is repeated up to the given number of times, on another device if possible. A task over its timeout by more than 30 seconds is taken from the agent.
- If an agent loses contact for 30 seconds, its work is returned to the queue without a limit on the number of times. When a task sets retries together with their reasons or a delay (`control.retry`), the loss of a device counts as an ordinary error of the type `agent`: it uses up one retry, waits for the delay and, if this reason is not selected, ends the task; a repeated result of a part already accepted is dropped. Programs must handle a repeated run with the same data correctly.
- After Main restarts, agents continue working, and Main assigns their tasks to them again.
- Among suitable devices Main considers the results of the speed test, the past duration of the same tasks, files already downloaded and load; the reason for the choice is shown in the attempt of the task.
- A task with program requirements (`python>=3.12`, `ffmpeg`) is assigned only to devices on which the agent has detected the required versions. The owner's rules (hours, idle time, temperature, power) are described in [2.5](#25-device-settings).
- Tasks over a storage file run first on the devices that hold its pieces ([section 5](#5-distributed-storage)).

### 4.4. Dependencies, schedules and labels

- **Dependencies.** A task with "Start after" waits for the given tasks, up to 20, to succeed; if any of them fails or is cancelled, the dependent task ends with an explanation. The data option "Result of another task" passes the result of an earlier task to stdin, which forms a reduction after distributed processing (MapReduce).
- **Schedules.** A task repeats by a cron expression of five fields (minute, hour, day, month, weekday; `*`, lists, ranges and steps are supported). A schedule has a time zone and a rule for when the previous run is still going: start one more, skip, wait or cancel the previous one. The panel shows the next runs. A whole series of separate tasks, a chain or a template can repeat. Creating a task together with a schedule is atomic: with a error in cron nothing is created. The sample task is protected from deletion. All schedules are on the tab **Tasks → Automation**.
- **Event rules** launch a template when a file appears in a storage folder, a GitHub branch is updated, a task is completed or a request is received at the address of the rule (`POST /work/hook/ID` with the rule key). A repeat of the same event does not create a second run (for HTTP, by `Idempotency-Key`), the rule skips files of its own and trial runs, and the number of concurrent runs and of runs per hour is limited.
- **Device labels** are set in the device settings or with `-labels`; a task with labels runs only on devices that have all of them.

### 4.5. Notifications

When a task is completed, Main sends a CloudEvents 1.0 event to the given address (`application/cloudevents+json`, type `org.orbita.task.done`, `org.orbita.task.failed` or `org.orbita.task.cancelled`) with the state, duration and beginning of the result. There are up to three delivery attempts. Users may use only external HTTPS addresses.

### 4.6. Output files

Files written by the program to the folder `CLUSTER_OUTPUT` (`/output` in a container) are transferred to the distributed storage after a successful run and attached to the task; for a distributed task, they are placed in folders `task-name/part-NNNN/`. The storage limit applies to users.

Standard output of up to 64 KiB is kept with the task. Longer output and a merged group result over 4 MiB are saved as a file in the folder `Full outputs`: the task card shows the beginning, the **Download** button and `input.from` pass the whole text. The file is deleted with the task; if moved to another folder, it remains.

### 4.7. Repeating slow parts

When at least 75% of the parts are done and some part takes longer than the greater of 30 seconds and twice the median duration of finished parts, Main starts a copy of it on another device with free resources. The first result counts, the other run is stopped. For programs with side effects turn this off in the "Result" section.

### 4.8. Data exchange between parts

If "Runs exchange data" is enabled, all parts start simultaneously once the suitable devices have sufficient capacity for all of them. By default, the exchange is performed through Main. With [exchange between agents enabled](#exchange-between-agents), Main itself selects a leading device, and programs require no modification: they communicate with their own agent. Container tasks reach the same device through Main. If the leading device disappears and the task allows retries, Main starts the group again.

The manual option with a custom HTTPS address is described below. If `ORBITA_MESH_PEERS` is set, only it is used.

On a trusted device add `-mesh-listen 127.0.0.1:8792` to the agent command. Publish this address behind an HTTPS proxy that all participants can reach. On the controllers set `ORBITA_MESH_PEERS=compute-a=https://mesh-a.example.net,compute-b=https://mesh-b.example.net`. The names on the left must match the names of the agents. For a local test, `http://127.0.0.1:8792` can be used. The proxy must pass requests of up to 8 MiB and wait for responses longer than 10 minutes. The agent requires access to `POST /mesh/control` on Main.

When a task is created, Main selects one online Mesh node and keeps the choice for the whole group. The node only passes messages; therefore, it does not require `-allow-code` or free memory. For tasks with labels a node with the same labels is selected, for tasks of users a device open to them. If no such node exists, Main is used. If the node is disconnected before the group starts, Main assigns another. New agents receive the direct address in `CLUSTER_MESH_URL`; requests of earlier agents are forwarded by Main to the same node. The coordinator checks the group key, renews permissions each 3 seconds and can use them for up to 30 seconds without Main. The state of steps and of the dictionary is in the coordinator's memory. A change of Main keeps the selected session. If the coordinator does not return in a minute and a half, Main fails the group. Repeat it as a whole, because an unfinished step cannot be moved safely without its state.

| Request | Purpose |
|---|---|
| `POST {CLUSTER_MESH_URL}/barrier?part=N&name=NAME` | Wait for all parts at a step |
| `POST {CLUSTER_MESH_URL}/allreduce?part=N&name=NAME&op=sum\|mean\|max\|min` | Combine JSON arrays of numbers element by element; each part receives the result |
| `POST {CLUSTER_MESH_URL}/gather?part=N&name=NAME` | Collect the data of all parts in order |
| `PUT {CLUSTER_MESH_URL}/kv/KEY`, `GET …/kv/KEY?wait=S` | A shared dictionary that can wait for a key to appear |

Requests carry the header `X-Mesh-Token: {CLUSTER_MESH_TOKEN}`; a step waits up to 10 minutes, a message is up to 8 MiB. In Python use the class `Mesh` from `sdk/orbita.py`:

```python
from orbita import Mesh
mesh = Mesh()
weights = mesh.allreduce(local_weights, op="mean")  # average the parameters over the parts
mesh.barrier()
```

### 4.9. Templates and parameters

A template is a description of a task or chain with questions: string, number, range, list, switch, file, folder, secret. Each change has a version; versions are compared and restored, and tasks already started remember theirs. The author opens a template to users with the rights to run it, view the source or change it. Another user's template can be run without seeing the source, and then the source is not shown on the task card either.

**Approval.** A user without the right to run their own code can run only approved versions and the built-in templates. An administrator or a role with "Approve templates" approves them; a new version requires a new approval.

The built-in templates: video conversion, [distributed video processing](#414-distributed-video-processing), images, image upscaling, speech recognition, text from PDF, tables, model training, Blender render, a project from GitHub. Python libraries are installed automatically; FFmpeg, Tesseract and Blender must be on the device, otherwise the plan names the missing program.

**Secrets** (the tab **Tasks → Secrets**) are stored on Main in encrypted form, are not displayed again and are not included in exports, copies of descriptions and logs: matching values in the output are replaced. They are provided only to devices marked as a **Trusted device**. The owner of the device and the program itself can read the value.

### 4.10. Chains of stages

A chain is a graph of stages without cycles. A link sets the order of execution: a stage starts after those before it have succeeded. The state of a chain is kept on Main, so it continues after a restart.

#### Kinds of stages

| Stage | YAML field | Purpose |
|---|---|---|
| Program | `task` | Any [program](#42-running-programs) with its own resources, retries and way of joining results |
| Split, processing and joining of parts | `type: split`, `parts`, `reduce` | [Splitting work with a program](#413-splitting-work-with-a-program) |
| Template | `template`, `params` | A ready template of a task or a [nested chain](#nested-chains) |
| Files | `files` | Copying, moving, deleting, writing and listing files of the storage |
| Merge | `merge` | Joining outputs: `lines` one after another, `json` as a list, `sum` as a sum of numbers |
| HTTP request | `http` | A [request to an external service](#http-request) |
| Condition | `if` | A choice between the branches `yes` and `no` |
| Approval | `confirm` | [Waiting for the decision](#approval) of a user |
| Notification | `notify` | A message to Telegram, Slack, Mattermost, Discord or a webhook |

Files, merges, requests, conditions, approvals and notifications are handled by Main; they need no devices.

#### Data and conditions

Results of earlier stages are inserted into the fields of later ones:

| Placeholder | Value |
|---|---|
| `${{ stages.NAME.output }}`, `.lines` | The output as a whole or by lines |
| `${{ stages.NAME.json.field }}` | A field of an output in JSON |
| `${{ stages.NAME.files }}`, `.file`, `.folder` | Files of the result, the first of them, their folder |
| `${{ stages.NAME.job }}` | A reference to a result of any size, for `input.from` |
| `${{ stages.NAME.state }}`, `.error`, `.branch`, `.status`, `.by` | State, error, chosen branch, HTTP status code, author of the decision |

Conditions are written as expressions: `stages.count.json.words > 10 && contains(stages.a.output, "ok")`. The field `when: failure()` runs a stage after a failure, `when: always()` in any case, and `on_error: continue` continues the chain after a failure of the stage itself. The outputs of a condition and an approval are referred to as `after: [check.yes]`.

A stage with `mode: separate` runs its values as separate tasks and ends with the last of them. Its `output` is a JSON list with the outputs of the tasks in the order of values; the reference `.job` does not work for such a stage. A `merge` stage with the field `to` saves the result at the given storage path; without it, a result exceeding 64 KiB is placed in the folder `Full outputs`.

#### HTTP request

```yaml
- id: publish
  after: [report]
  http:
    url: https://example.org/api/reports
    method: POST                              # by default GET, or POST when there is a body
    headers: {Authorization: "Bearer {TOKEN}"}
    secrets: {TOKEN: reports-key}             # replaced in the headers and the body
    body: '{"text": "${{ stages.report.json.title }}"}'
    timeout: 30                               # seconds, up to 600
    retries: 3                                # on network errors, 429 and 5xx
    to: Answers/report.json                   # save the answer as a file
```

A status code outside 200–299 is a failure of the stage unless `any_status: true` is set. In a request with a secret, the server address must not contain placeholders. Requests of users are not sent to addresses inside the network. If Main is restarted during a request that changes data, the request is not repeated and the stage ends with an explanation.

#### Approval

```yaml
- {id: approve, after: [build], confirm: {text: "Publish version ${{ stages.build.output }}?", timeout: 86400, otherwise: no}}
- {id: deploy, after: [approve], template: deploy-site}
- {id: cancel, after: [approve.no], notify: {text: The publication was declined}}
```

The chain waits for the decision of its owner or an administrator; the question is sent to the notification address. After a refusal, only stages linked to the output `no` run. If no decision is made within `timeout`, `otherwise` applies (`no` by default). The author of the decision and the comment are kept in the stage.

#### Nested chains

A `template` stage also runs a template of a chain. The result of such a stage is the output and files of the last stages of the nested chain, or a JSON list when there are several. Suspending and cancelling extend to the nested chain. Chains are nested up to five levels deep; a chain cannot contain itself.

#### Builder and studio

| Action | How |
|---|---|
| Add a stage | A double click on an empty place, or a button of the stage bar |
| Link stages | Dragging from the right edge of a stage; released on an empty place, it creates the next stage |
| Insert a stage into a link | A click on the link |
| Open the menu of a stage or a link | The right mouse button or Shift+F10 |
| Move the diagram | Dragging an empty place, or the middle mouse button |
| Select several stages | Shift and a click, or a frame |

The **Full screen** button opens the studio. On the left is the tree of stages with their source files and actions by system, and a search by name and code; in the centre, the diagram and a code editor with tabs; on the right, the settings; below, the problems, parameters and progress of a run. A run does not leave the studio: states are shown on the diagram, and an error opens the line of code it came from. Keyboard shortcuts are listed in the **More actions** menu.

**Running a single stage** (Ctrl+Shift+Enter) executes only the selected stage. The results of the stages before it are taken from the latest suitable run, and the other stages are skipped.

**Editing a template** ends with saving a new version or with the button **Finish editing**, which returns to the template without saving or detaches the work from the template. A draft begun before the template was opened is restored.

#### Page of a run

The page shows the state of each stage and allows the chain to be suspended and cancelled, repeated from a stage, or a stage to be skipped with its result specified manually. Finished stages are not run again. A chain keeps a full copy of the description and the version numbers of templates selected when it was created: a new version of a template affects neither a chain already started nor a repeat of its stage. A new run takes the new version, an exact repeat the previous one. If access to a template is revoked, the stage ends with an explanation.

### 4.11. Descriptions in YAML and JSON

```yaml
orbita: 1
name: Photo processing
params:
  - {name: folder, title: Folder, type: folder, required: true}
  - {name: size, title: Longest side, type: number, default: 1600}
  # labels are names of the options in the same order; more puts it under "Other parameters"
  - {name: format, title: Format, type: list, default: jpg, options: [jpg, webp], labels: [JPEG, WebP], more: true}
task:
  program: {file: app, command: python main.py}     # code, file, git, image, profile, search, pi, job; systems, convert
  input: {files: ["${{ params.folder }}"], per_file: true}   # text, values, range, matrix, rows, files, from
  distribute: {merge: lines, keep_going: true}      # merge: sum, lines, json, table, parts
  environment:
    packages: [pillow]
    tools: ["python>=3.10"]
    env: {MODE: fast}
    secrets: {API_KEY: my-key}
    mounts: [{folder: Models, path: models}]
  resources: {cpu: 2, memory_mib: 1024, timeout: 3600, gpu: {vendors: [nvidia, amd], memory_mib: 4096}}   # device, labels, os, disk_mib
  control: {retries: 2, retry: {on: [network, agent], delay: 30}, checkpoints: true, project: Photos}
  result: {folder: Done}
schedule: {cron: "0 3 * * *", zone: Europe/London, overlap: skip}
```

A chain has `stages` with a list of stages (`id`, `name`, `after`, `when`, `on_error` and one action: `task`, `template`, `files`, `merge`, `if`, `notify`, `http` or `confirm`, [4.10](#410-chains-of-stages)) instead of `task`. Unknown fields and type errors are shown with the line number.

`matrix` runs all combinations, `rows` the selected ones: `rows: [{rate: 0.1, size: 16}, {rate: 0.01, size: 64}]`. `distribute.parallel` limits the number of concurrent runs on all devices together, also with `mode: separate` and in scheduled runs.

The form opens a description only if it can write it back without losses. Otherwise the text remains in the editor, and the panel names the fields the form does not have. The **YAML** button or `cluster export` exports the description of any task and chain; values of secrets are not included. A repeated task, a scheduled run and a repeat of failed parts are exported with the names and values of the parameters of that very run. Examples are in `examples`: `task.yaml` with a project folder, `sweep.yaml` with 36 combinations and `chain.yaml`.

### 4.12. Progress, logs and checkpoints

A program reports about itself by appending JSON lines to the file `CLUSTER_PROGRESS`; any language can do this, and programs without such lines operate as before:

```json
{"progress": 0.4, "step": "epoch 3", "message": "…", "metrics": {"loss": 0.12}}
{"file": "report.csv"}
{"checkpoint": "0003"}
```

`file` sends a file from `CLUSTER_OUTPUT` to the storage immediately. `checkpoint` saves a ready folder from `CLUSTER_CHECKPOINTS`. In Python the classes `Progress` and `Checkpoint` of the SDK do the same ([8.2](#82-python-sdk)).

**Checkpoints** are enabled in the task. After a failure or a move the program receives the latest ready checkpoint in `CLUSTER_RESTORE`. A checkpoint is suitable only for the same program with the same parameters and data. If a program does not save checkpoints, a retry starts from the beginning, which is stated on the card.

**The log** separates output, diagnostics and messages of the agent, is kept by parts and attempts, can be searched and downloaded. Main sends a downloaded log as a stream and does not gather it in memory. It sorts a large log by time in temporary files next to the state: this requires free space of about the size of the log, and twice as much for very large ones. Two exports are prepared at a time, the others wait. **Attempts** show the device, the type of error (program, environment, network, resources, time, agent) and the use of CPU and memory. Retries can be limited to types of errors and given a delay. A queued task can be placed **on hold**, and a running task can be cancelled; cancellation also stops its child processes.

**Projects and comparison.** Tasks with a common project are gathered into a table: parameters, metrics, duration, usage, device, code version. The best task according to a metric can be selected, its parameters repeated, and the data exported to CSV or JSON.

### 4.13. Splitting work with a program

A program can itself decide the number of parts and what each of them requires. There are three types of chain stages for this; in the builder they are the blocks **Splitting**, **Processing parts** and **Merging parts**. A full example is `examples/split.yaml`.

**Splitting** (`type: split`) writes a manifest to `CLUSTER_OUTPUT/manifest.json` (up to 16 MiB) or prints it to stdout (up to 64 KiB):

```json
{"version": 1, "parts": [
  {"id": "000001", "input": {"start": 0, "end": 30}, "weight": 30, "streams": ["input.mp4"], "bytes": [0, 1048576]},
  {"id": "000002", "input": {"start": 30, "end": 60}, "weight": 30, "resources": {"cpu": 4, "gpu": {"memory_mib": 2048}}}
]}
```

| Field of a part | Meaning |
|---|---|
| `id` | A permanent name: up to 64 Latin letters, digits, `.`, `_`, `-`. Does not change in repeats |
| `input` | Any JSON data up to 64 KiB. The program reads it from stdin; a string is passed as text |
| `format` | `json` passes a string in quotes; therefore, the text `"1"` differs from a number; `Split` of the SDK writes this. Without the field a string is passed as text |
| `weight` | Share of the work, 1 without the field. The total progress is counted by weights |
| `files`, `streams` | Files next to the program and files to read by ranges. The names refer to files the splitting stage made or received (in the same version), then to the storage |
| `bytes` | Approximate range of the first file of `streams`: the part is first offered to the device that contains this data, and the agent does not read ahead past its end |
| `tools`, `resources` | More requirements, and resources instead of those of the task: `cpu`, `memory_mib`, `disk_mib`, `timeout`, `gpu`, `labels`, `os`, `device` |

The whole manifest is checked before the run: the version, unique names, the owner's rights to files, devices and video cards. An unknown field is an error. The resources of one part do not change the limits of the others.

**Variants.** The list `variants` of a manifest describes ways to run the parts, the best first: `{"name": …, "tools": […], "resources": {…}, "input": {…}}`. Main selects the first that at least one connected device can run, by the same rules as when it distributes work (labels, cards, memory, permissions). The values of a variant are added to each part but do not replace its own. If none fits, the stage ends with a reason for each device; it can be repeated after a device is connected.

The parts are saved with the task; therefore, their boundaries do not change after Main restarts.

**Processing** (`type: parts`) receives the manifest in the field `input: {manifest: "${{ stages.split.job }}"}`; a storage file can be specified instead of a task, in which case a chain is not required. Each part is an ordinary run: retries, priorities, labels, limits and copies of slow parts apply. `distribute: {merge: parts}` passes a list in the order of the manifest to the merge: `id`, `state`, `output`, `files`, `worker`, `attempts`. Files are found by ID: `CLUSTER_FILES_MAP` is the path to a JSON "file ID: path inside `CLUSTER_FILES` or address" (in Python, `Split.path(r["files"][0])`). A file is stored under its own name; if names coincide, all such files are placed in folders `stage/part/`.

**Merging** (`type: reduce`) reads this list through `input: {from: "${{ stages.work.job }}"}` and the files of the parts through `environment: {files: ["${{ stages.work.files }}"]}`. If a part is unusable, the program writes the line `{"redo": ["000002"]}` to `CLUSTER_PROGRESS` and fails: only the named parts are run again, then the merge. The field `redo` of the stage defines the number of such returns (up to 10). Parts of the stage specified in `input.from` are returned; if the source is ambiguous, no repetition takes place, and the reason is given in the error of the stage.

A part can be repeated manually: the page of a chain run shows the parts on a scale, each with its device, parameters, log and a **Repeat the part** button. `cluster redo ID -stage work 000002` and `POST /work` with the action `chain-redo` do the same. The other parts keep their results: files cleaned up after the merge return from trash, and only the parts whose files are deleted permanently (after a week by default) are computed anew. A part is looked up first by `id`, then by number.

Files belong to a single attempt: data sent by a lost run or by the superseded copy of a slow part is not included in the result.

**Reading by ranges.** Files from `environment.streams` are not downloaded in full. For the time of the run the agent opens an address `http://127.0.0.1:…` that supports `Range`; FFmpeg, Python and any program with HTTP can read it. FUSE is not required; therefore, this works the same on Windows, macOS and Linux. The data is obtained from the nearest source: the device cache, its own copy of a piece, another device directly or through a relay, or Main. During sequential reading, the agent requests from 1 to 16 MiB ahead; after a change of position, reading resumes from 1 MiB. The cache takes 4 GiB and a quarter of the free space at most; each block is kept with a checksum and is read again if damaged. The device that provides a range first checks the whole piece against its SHA-256. The address contains a random key and is closed together with the run; the keys of S3 and Main are not provided to the program. Such files are passed to containers in full. Folders attached through FUSE are read in the same way.

Stages can also use `${{ stages.NAME.inputs }}` (the files the stage received), `${{ cluster.devices }}`, `${{ cluster.tools }}`, a JSON with the number of available devices by program, and `${{ cluster.room }}`, a JSON with the resources of these devices without names: `devices` (`count` of equal ones, `cpu`, `memory_mib`, `tasks`, `cards`, `labels`, numbers of programs in the common list `tools`) and `cpu` if the owner has a limit.

### 4.14. Distributed video processing

The template **Distributed video processing** (`template:orbita-video-distributed-en`) transcodes one file on several devices. The template "Video conversion" is for many small files: one device handles each.

```bash
cluster run template:orbita-video-distributed-en -p source=Cinema/film.mkv -p codec=h265 -p device=auto -wait
```

1. **Analysis.** FFprobe finds the tracks, timestamps, colour and HDR. The end of the video is checked against the index of the file, and part boundaries are selected near key frames. A file that ends earlier than specified in the MP4 index or the MKV statistics is rejected. If there are few key frames, a boundary is placed at an ordinary frame.
2. **Encoding.** Each part takes the frames `[start, end)` by the timestamps of the source stream; therefore, neighbouring parts neither overlap nor leave gaps, even with a variable frame rate. Decoding starts a group of frames earlier: a frame marked as a key one may require the previous ones (Open GOP, CRA). A finished part is checked on the device: the number of frames is compared with the source, reading must reach the end of the part, and timestamps and decoding are checked.
3. **Merging.** The set, order, checksums and stream settings are checked; unusable parts are run again. The video is joined without transcoding, and sound, subtitles, chapters and metadata are taken from the source file in full. The finished file appears in the storage only after a check of the number of frames, the end of the last frame, the start and end of each audio track relative to the image, and decoding at the joints.

| Parameter | Meaning |
|---|---|
| `split` | `virtual` reads ranges of the source file; `physical` creates separate segments cut without transcoding (if the stream cannot be split safely, there are few independent points or the frame rate changes, `virtual` is used, and the reason is stated in the result); `copy` places a full copy on each device |
| `segment`, `parallel` | Part length in seconds and the number of concurrent parts. With `segment=0` (the default) the length depends on the video duration and the number of parts that suitable online devices can encode simultaneously: from 10 to 60 s on a CPU, from 20 to 120 s on a video card. If no suitable devices are online at launch, 45 s is used. A short video is divided equally; for a long video, several parts correspond to each place so that a slow device does not delay completion |
| `device`, `mix` | CPU, video card or automatic choice. One encoder handles all parts; `mix` allows different video cards and enables full decoding of the result |
| `labels` | Encode only on devices with these labels |
| `keep` | Keep the parts after the merge |

**Dolby Vision.** Metadata of profiles 5, 8.1 and 8.4 is carried over frame by frame when encoding on a CPU: to H.265 with the same profile, profiles 8.1 and 8.4 also to AV1 (profile 10). FFmpeg 7.1 or newer is required. Video cards and H.264 do not support it: the compatible HDR10 or HLG image is retained, which is stated in the result. Profile 5 has no compatible image; therefore, a task with unsuitable parameters is rejected with a reason. With automatic choice of the device a CPU encodes such videos.

**Checking encoders.** Once a day and after FFmpeg changes, the agent encodes several frames with each encoder (NVENC, Quick Sync, AMF, VAAPI, VideoToolbox and software ones) and reports only the working ones. They become requirements for a device: `ffmpeg.hevc_nvenc`, `ffmpeg.hevc_nvenc.10bit`, `.4k`, `.8k`, `.4k.10bit`, `ffmpeg.decode.cuda.hevc`; `|` separates several options. The scheduler does not exceed the number of NVENC concurrent sessions (`ffmpeg.nvenc.sessions`, measured up to 12).

**Speed.** `python bench/video.py cluster.exe` compares 1, 2, 4 and 8 agents on one computer. Specify the address of a separate empty PostgreSQL database for measurements in `ORBITA_BENCH_DATABASE_URL`; the database of the working cluster is not used.
Measured on one computer with 24 threads: 80 s of 720p video, H.265, parts of 5 s, 2 CPU for each agent, the whole file on Main:

| Agents | Time | Speedup | Network of agents | Disk of agents | Main |
|---|---|---|---|---|---|
| FFmpeg without a cluster, 2 threads | 45 s | | | | |
| 1 | 56 s | 1 | 36 MiB | 79 MiB | 1% of a core, 39 MiB |
| 2 | 32 s | 1.75 | 79 MiB | 122 MiB | 3%, 41 MiB |
| 4 | 23 s | 2.4 | 124 MiB | 166 MiB | 6%, 38 MiB |
| 8 | 16 s | 3.5 | 148 MiB | 190 MiB | 8%, 39 MiB |

The agents shared the cores; separate computers were not measured. The analysis, starting FFmpeg, the check and the merge take several seconds: processing a short video on one device is advisable.

### 4.15. Plugins

Plugins add tools and pages of other developers from a GitHub repository or a ZIP archive: wrappers over programs, libraries and models, distributed processing, an interactive interface. A plugin tool is a template `PLUGIN:TOOL`, and it is therefore available in the task catalogue, chains, schedules, rules, the CLI and the API. The **Plugins** section installs, disables, updates and restores versions; programs without a container and WebAssembly run only on trusted devices.

[Plugin guide](https://github.com/nnveter/orbita/blob/v1.14.0/docs/plugins.md): installation, private repositories, development of plugins, the UI SDK, permissions and limitations. An example is `examples/plugins/media-demo`.

## 5. Distributed storage

Main maintains the catalogue of files and parts, stores the encryption key and manages the placement of copies. Encrypted parts of files, code and builds are kept on devices and in connected buckets. If no space is yet available for them, Main can temporarily store the data in a local buffer.

### 5.1. How the storage works

- **Parts.** A file is split into parts at line ends (64 MiB by default, larger for large files, 256 MiB if the size is not known beforehand; the size is set in the cluster settings and when uploading). A distributed task processes each part in a separate run, if possible on a device that contains it.
- **Copies.** The number of copies of each part is set for the cluster, a folder or a file (2 by default); each copy is on a separate physical computer; therefore, there are never more copies than computers with storage and buckets. Agents of one computer are found by hashes of hardware identifiers (MachineGuid, `/etc/machine-id`, IOPlatformUUID, the identifier of the Docker Desktop virtual machine) or by the computer name in the device settings.
- **Encryption.** All files, uploaded code, archives and builds of projects are always encrypted (AES-256-CTR). The key of each part is derived from the storage key and the random vector of this part; a task receives the key of its own part only, which cannot decrypt others. The storage key is in the state of Main and is not sent to devices. Parts written by earlier versions are encrypted anew in the background.
- **Transfer.** By default, data passes through Main. For restoring copies and reading parts of a data set, [exchange between agents](#exchange-between-agents) can be enabled. While there are no storage devices, Main stores the parts (encrypted) and moves them to devices when they appear.
- **Restoring.** When an agent stops responding, Main marks it as offline after 30 seconds. With a reverse index it finds the parts tied to the device and checks them in portions of 512. The device has 5 more minutes to return. If it does not, parts with a single available copy are the first in the queue to be restored. If all copies are unavailable, at least one of them must return.
- **Background operations.** Main does up to 8 operations per pass and continues with the queue after a short pause. The speed of background copying is limited to 64 MiB/s by default. When a new computer or bucket appears, Main looks again at the parts that lacked a place. After a restart and once a day Main checks the whole catalogue in portions. The Placement tab shows unavailable parts and parts for which no space is yet available on a separate device.
- **A device returns.** The agent sends the list of its parts as a stream. Main compares it with the catalogue and removes extra copies. The integrity of contents is checked separately, by default for some of the copies each 10 minutes. A full verification can be started and monitored on the Placement tab.

Storage is on by default on agents (`-storage=false` turns it off). Data of users is kept only on devices with "User access" on.

#### Exchange between agents

**The standard method.** Open the **Network** section of the panel and set "Exchange between devices" to "On". The exchange can also be changed there for an individual device. Devices with agent 1.8 open TCP port 8791 themselves; Main determines their addresses, requests neighbouring devices to verify each port and displays the result. Addresses, relays and the leading device for exchange between parts of a task are selected automatically. If a port is closed, a command for the firewall is displayed next to it; meanwhile, data is transferred through another device or Main. For a single device the mode is changed in its settings. The owner can forbid the exchange permanently by starting the agent with `-peer=false`.

The agents report the addresses themselves. A connection is accepted only with a certificate whose fingerprint Main received from the same device, and the parts are encrypted; an incorrect address therefore does not disclose data.

**The manual way** with fixed addresses is described below. If `ORBITA_PEERS` is defined, its addresses take precedence over those detected.

For a task the agent first looks for a part on its own disk. When reading from another device and when restoring a copy, Main offers a direct connection, then a relay if required. If both ways are unavailable, the ordinary transfer through Main remains. The order is fixed. Ports on a router are not forwarded automatically.

In the example `disk-a` contains a file, `worker-b` receives its parts, and `bridge` can pass them on when the first two devices have no direct way. Main and these devices require version 1.8 or newer. Keep the usual addresses of Main, keys and options. Replace the IP addresses with actual ones.

1. In the environment of Main set `ORBITA_PEERS=disk-a=192.168.1.10:8791,bridge=192.168.1.20:8791` and restart Main. Only devices that accept connections are listed here. Other agents must be able to reach the address. For IPv6 write `[address]:port`.
2. On each device run the matching command with its own key in `CLUSTER_WORKER_TOKEN` and the address in `CLUSTER_SERVER`. For agents already installed, add the flags to their commands.

```sh
cluster worker -name disk-a -peer-listen 192.168.1.10:8791
cluster worker -name worker-b -peer
cluster worker -name bridge -peer-listen 192.168.1.20:8791 -peer-relay
```

For a direct way the first two devices and the address of `disk-a` are sufficient. If both devices are behind NAT, `-peer` and outgoing access to the third device `bridge` are sufficient for them. Then `ORBITA_PEERS` requires only the address of `bridge`. A listening agent must offer storage. A relay can also receive ordinary tasks and replicas of its own. Restrict incoming TCP on the selected port to the network of the agents. In a container the port must be reachable by other devices.

Main checks the assignment of the task or selects the receiver of a replica. Over the control channel it provides a one-time permission for one part, valid for 15 seconds, and the fingerprint of the TLS certificate. A relay joins two outgoing streams and passes encrypted data without the key of the part. The receiver checks the size and SHA-256 before use. If an address does not respond, the agent does not try it again for 30 seconds and takes the next route immediately. The input of a task requires a temporary file the size of a part. Copying replicas respects `ORBITA_REPAIR_MIBPS`. For old agents, parts with the old encryption scheme, the buffer of Main and buckets the former way is available.

In the **Devices** section open the card of the receiver. It shows the amounts received directly and through a relay since the start of the agent. A relay also shows how much it passed on. The Main metric `orbita_peer_repair_bytes_total` counts only confirmed copies by the routes `direct` and `relay`. To return to the former mode, remove `ORBITA_PEERS` and restart Main. To close the listening ports, restart the agents without the exchange flags.

### 5.2. Working with files

The **Storage** page is a file manager: folders, dragging of files and folders from the system file manager to any part of the window, moving and copying (a copy uses the same parts and occupies no space), trash (7 days by default), versions upon overwriting (10 by default), preview of text, CSV, JSON, images, video, audio and PDF, and search in all folders. An upload resumes after a lost connection; the folder, the number of copies and the part size are specified upon uploading. It is also possible to download from a link (a storage device downloads the file, bypassing Main), make public links with an expiry date and a password, and share folders with users. The used and free space is displayed to a user according to the applicable limit.

The **Placement** tab of the Storage section shows everything the storage contains, including what is not in the list of files: earlier versions, unfinished uploads, code and builds, data waiting to be deleted and parts on devices that Main does not know about. Each can be deleted. Versions follow the file when it is renamed and are deleted with it.

### 5.3. Storage devices and external buckets

On the **Placement** tab the **Configure** button sets the amount of disk and storage, the physical computer and user access, and the **Withdraw** button takes a device out of storage (the device card has the same actions):

- **Temporarily**, for maintenance, up to a month: the data remains on the device, no new copies arrive, and while the device is offline its copies are not replaced. Upon expiry of this period, the device returns to normal operation.
- **Permanently, with data transfer**, before a device is withdrawn from service: all copies are transferred to other devices and then erased, including parts unknown to Main. If no other computer is available for a second copy, one copy remains. The sole copy is not deleted until a destination for it is available; this is reported by the panel.

#### S3 storages

A bucket of any S3-compatible service (AWS, Yandex Object Storage, Selectel, MinIO, Cloudflare R2) is connected in one dialog: **Storage → Placement → S3 storages** or **Upload → Connect S3**. The purposes are selected individually and can be combined.

| Purpose | What it does | Permissions of the key |
|---|---|---|
| Reading | Files of the bucket appear as a storage folder and are open to tasks without copying to the cluster | `s3:ListBucket`, `s3:GetObject`; a public bucket requires no key |
| Writing | Task results and uploaded files are saved to the folder and kept only in the bucket | `s3:PutObject`, `s3:AbortMultipartUpload` |
| Allow replacing and deleting | Files of the bucket can be replaced, renamed, moved and deleted. Otherwise a new file whose name is taken receives another name | `s3:DeleteObject` |
| Cluster storage | The bucket contains encrypted parts of the cluster's data in the same manner as devices. Only encrypted data is accessible to the provider | write, read, delete |

- Main keeps the list of files of the bucket and the secret key encrypted. The files take no space in the cluster and are not part of limits and the integrity check. The number of objects is not limited.
- All tasks accept these files: a file next to the program, a folder with one file per run, an attached folder, `environment.streams`, templates, line-by-line processing of a large text (each line is included in exactly one part).
- Devices read and write objects directly with temporary links to one object; Main does not distribute the key of the bucket. If a device cannot reach the bucket, data is transferred through Main. "File exchange only through Main" disables the direct exchange.
- The list is updated on a schedule (once an hour by default) or manually; event rules react to new objects. An object changed in the bucket counts as a new file: a task started with the former one fails instead of reading other data.
- Deleting from a bucket cannot be undone: S3 files have no trash and earlier versions. Objects are copied, moved and deleted in the background; failed operations are shown in the row of the storage and can be repeated.
- Access is granted to users in the same manner as for an ordinary folder. **Copy** downloads selected files to storage devices.
- Objects of the Glacier and Deep Archive classes are skipped. Disconnecting does not affect the contents of the bucket.

**Processing from S3 to S3.** Connect a bucket with source files (reading is sufficient) and a bucket for results (writing); it can be one bucket with different folders. In the menu of the source folder select **Process all files** or **Run a template** and specify a folder of the second bucket as the result folder. The matching piece of a task description:

```yaml
input: {files: ["folder:Archive/2026"], per_file: true}
result: {folder: Results/2026}
```

**Writing without replacing.** Main sends new objects with the condition `If-None-Match: *`; therefore, an existing object is not overwritten even if it is not in Main's list, the key has no read permission or several places write simultaneously. If a name is taken, the file is assigned an available one: `report (2).pdf`. Clients of WebDAV, the S3 API and folder synchronisation are rejected in this case because they rely on the exact name. When a bucket is connected, Main verifies that the service complies with the condition for both whole and multipart objects. If the service does not support it, writing without replacing is not enabled. The check uses the object `orbita-check-add-only`. It is deleted immediately, or remains in the bucket (7 bytes) if the key has no permission to delete.

A complete example is [examples/s3-pipeline.yaml](examples/s3-pipeline.yaml). When it runs again, the results of the last run are replaced if replacing is allowed; source files of the run are not replaced. To process new files automatically, create a rule with **Process new files** in the menu of the source folder.

The **Used space** block on the same tab shows everything that occupies space, including programs and builds that are not among the files. The purpose of storage is indicated for each: a task, a project version, a template, chain, rule or schedule. Unnecessary data can be deleted individually or all together with **Delete unused**, along with the associated finished tasks and earlier project versions. The running version of a project, the version to return to, templates, rules and schedules are not affected. Data deleted while a device was offline is erased upon its return; if the device does not return, the waiting can be terminated.

If all devices with copies of a file are offline or revoked, it remains in the list marked "unavailable", and the panel names these devices. The data appears again when any of them connects, even with a new key and under another name, if its working folder is intact. The data folder has a number of its own (`blobs/.store-id`): Main uses it to move the records of copies to the new device name. Do not copy this file to other computers. Before a key is revoked, the panel displays a warning about files stored only on this device.

### 5.4. S3 and the network drive

- **The S3 API** at the address of Main (path-style addressing, Signature V4, including presigned links and aws-chunked): buckets are top-level folders; listing v1/v2, reading with Range, writing, copying, batch deletion and multipart upload are supported. Keys are created in "Access and connections".
- **WebDAV** at `/dav/` for Windows File Explorer, Finder, rclone, WinSCP and Cyberduck; a button in "Access and connections" provides a name and password (the panel key and any S3 key are also accepted). Locks (LOCK), modification times and empty files are supported; deleted files are moved to the trash. Windows File Explorer requires HTTPS to sign in with a password.

### 5.5. Command line

```text
cluster storage ls [FOLDER] [-r]
cluster storage put FILE_OR_FOLDER... [-to FOLDER] [-replicas N] [-chunk MiB]
cluster storage get PATH [WHERE]
cluster storage mv PATH... WHERE    cluster storage cp PATH... WHERE
cluster storage rm PATH... [-purge]  cluster storage mkdir FOLDER
cluster storage sync LOCAL_FOLDER -to FOLDER [-delete]
cluster storage import URL [-to FOLDER] [-name NAME]
cluster storage link PATH [-days 7] [-password P]
```

Uploads and downloads resume after a lost connection; `sync` uploads new files and those whose size has changed. Processing a file or folder with a distributed task:

```powershell
.\cluster.exe storage put D:\logs -to datasets
.\cluster.exe submit -dataset FILE_ID -pattern /me -cpu 8 -memory-mib 2048
```

### 5.6. Folder sync

The owner of a device opens a folder with the agent option `-sync-dir name=path` (it can be repeated), and the panel selects the storage folder to compare it with: **Storage → Automation**. The directions are both ways, only from the device, only to the device. Exceptions are patterns: `*.tmp`, `cache/`.

Before the first exchange, the list of changes is displayed, and nothing is transferred until confirmation. Nothing is deleted at the first connection. Uploads and downloads are compared by the SHA-256 checksum: a file appears in the storage only if it was received in full in one version, and one changed during the transfer is sent again. An unfinished download continues if its beginning matches the source, otherwise it starts again. If a file has changed on both sides, both versions are kept. Deletions are transferred only if so configured and are moved to the trash on both sides (`.orbita-trash` on the device); an unusually large deletion requires separate permission. The transfer of large files continues after a break.

### 5.7. File life cycle

A rule moves, packs into an archive or deletes to trash the files of a folder older than the given age, by extension and name. Before activation, the panel shows what it will affect. Input data of waiting and repeating tasks, chains and rules, checkpoints and, by default, task results are left alone. Rules run once an hour, and each run is written to the rule log.

### 5.8. Locations

The **Location** in the device settings denotes the physical site of the device. **Locations for copies** requires copies to be in at least the given number of locations; the ordinary restoring creates the missing ones. The **Placement** section shows which data is in only one location or on one computer and when the requirement cannot be met.

### 5.9. Storage folders inside a task

A task opens storage folders in `CLUSTER_MOUNTS`, in a container at the given path. They are read only by default; writing is allowed for each folder separately. Access is valid for the duration of the run and is withdrawn upon its completion or cancellation.

A folder is attached as a file system on Linux with `/dev/fuse` and the `SYS_ADMIN` right (root or a container with `--cap-add SYS_ADMIN --device /dev/fuse`): data is read as it is required. On Windows, macOS, Android and without FUSE the files are copied before the run, and changed ones are sent back after it succeeds. The plan and the device card indicate the mode; if "Mount only" is selected, a copy is not used.

Files can be processed directly from the menu of a file or folder: **Run a template**, **Process new files**. The card of a file lists the related runs.

## 6. Hosting sites and apps

The **Hosting** page runs sites, APIs and applications on devices that permit hosting (`-allow-hosting`). Incoming ports are not required: traffic passes through the outgoing tunnel of the agent; if the device is reachable (`-host-listen`, `-host-public`), Main connects to it directly.

### 6.1. Projects

A project is created from a GitHub repository, ZIP archive, HTML file or ready container image. Orbita recognises a Dockerfile, Next.js, Vite, Create React App, Astro, Nuxt, Node.js, FastAPI, Flask, Django, Python, Go and static HTML and proposes the build and launch commands.

**First site.** Leave some free resources for the project on a device that permits hosting. In the panel select **Hosting → New project → Archive**, upload `index.html` and click **Next**. Enter a name, for example `atlas-docs`, verify that the type is **Site** and click **Deploy**. Await the status **Running** and open the link under the project name.

| Type | Description |
|---|---|
| Site | Served from the build folder; for single-page applications unknown paths return `index.html` |
| App | Started with a command and receives requests on the port from the variable `PORT`; receives `BASE_PATH` and the project variables |
| Container | Built and run by Docker on a hosting device (an agent with `-allow-docker`) |

- **A build** is a cluster task on a device with `-allow-code`; the result (up to 2 GiB, changed in **Settings → Limits**) is saved to the storage as an immutable deployment. The build log and the log of each copy are available in real time.
- **Automatic deployment.** If Main has a public address, a GitHub webhook is created: the main branch is published as the main version, other branches and pull requests as preview versions with their own addresses. Without a public address Main checks the branch once a minute. Private repositories require a fine-grained token (Contents: read, Webhooks: read and write, Commit statuses: read and write), which is stored encrypted.
- **Going back.** Any successful deployment can become the main version without downtime.
- **Scaling.** The memory per copy and the number of copies are specified; the modes are "by free resources" and "by load" (requests per second and concurrent requests, with a delay before the removal of copies).
- **Sleep.** Preview versions and selected projects stop after 15 minutes without visitors, and the first request starts them again.
- **Branch preview versions.** Any branch is built with a button; automatic publishing and preview versions can be disabled, and in a repository with several projects each can monitor only its own folders.
- **Deploy address.** A secret address `/hosting/deploy/…` publishes the project on a request from a CMS or script; `?branch=name` builds another branch.
- **Environment variables** are set separately for all versions and for preview versions; a whole `.env` file can be pasted.
- **Access and rules** apply immediately, without a new publication: a password for the project or preview versions, a list of allowed addresses, limits on the rate and size of requests, a maintenance page, redirects and rewrites (`/old/*` → `/new/*`), response headers.
- **On a schedule.** Orbita requests the given paths by cron with the header `X-Orbita-Cron`; it cannot be forged from outside.
- **Traffic** of 24 hours: requests, visitors, response time, errors, availability, popular pages and referrers. The logs have the output of each copy and the last 500 requests.
- **Notifications** about publications, failed builds and outages are sent to Slack, Discord, Mattermost, Telegram or a custom address.
- **Prebuilt applications** (Uptime Kuma, Vaultwarden, n8n, Gitea, Grafana and others) are started from a gallery.

A static site serves `404.html`, opens `about.html` at `/about`, and files with a fingerprint in the name are cached for long.

**Container projects** are built from a Dockerfile, with Nixpacks, Railpack or Cloud Native Buildpacks, or are pulled from a registry as a ready image. The image is built on the device where it will run; the port is published only on `127.0.0.1` of the device. A persistent volume (`/data`) requires the project to be pinned to a device and run as one copy.

### 6.2. Addresses and domains

Without any setup projects are available at `https://main-address/s/name/`. The variable `ORBITA_HOSTING_DOMAIN=apps.example.com` assigns to projects the subdomains `name.apps.example.com`, and `name-xxxxxx.apps.example.com` for single deployments; they require the DNS record `*.apps.example.com` and a Caddy block that issues certificates on demand:

```caddyfile
{
	on_demand_tls {
		ask http://127.0.0.1:18080/hosting/ask
	}
}

https:// {
	tls {
		on_demand
	}
	reverse_proxy 127.0.0.1:18080
}
```

**Custom domains** are connected on the project card: the panel displays the required DNS record (A or CNAME) with copy buttons, and Main verifies it automatically and displays the status of the certificate. The `www` variant is connected with a redirect to the main domain. Several projects can serve one domain by path prefixes (`example.com` and `example.com/api`).

### 6.3. Placement of copies

Copies of a project are placed on different devices and, if possible, on different computers; a device is selected according to its latency to Main and the density of memory allocation. When resources run short, Main removes extra copies, suspends preview versions or moves copies without downtime. A copy is transferred if its device is disconnected, if it fails five times in succession or does not start within one and a half minutes. A request follows the route "visitor → Main → device" to the copy with the lowest latency; HTTP and WebSocket are supported.

### 6.4. Databases and permanent disks

The tab **Hosting → Databases and disks**. PostgreSQL 14–18, MySQL 8.0 and 8.4, Redis 7.2, 7.4 and 8 run in Docker on a selected device (`-allow-hosting -allow-docker`) with memory and disk limits, a readiness check and data kept between restarts.

- **Access.** A database listens only on the address of the device, the Docker bridge or an address of the device in the local network explicitly specified by the administrator. The port is not published to the internet, and no private network between applications is created. The connection string is in the secret `db-NAME`; connect it to a project under **Disks and secrets**. Changing the password updates the secret and restarts connected projects.
- **A disk** outlives project versions. A project with a disk runs as one copy on the device of the disk, otherwise two versions would write to the same files.
- **Backups** are made manually or on a schedule and kept in the cluster storage. Before restoring, the whole archive is checked: a damaged backup does not change the data. Restoration returns the database exactly to the moment of the backup: all data created later is lost. PostgreSQL prepares the copy in a separate database and swaps them in one transaction, which closes connections. MySQL and Redis are stopped, and the previous files are set aside in a separate volume. If an error occurs or the device restarts during the process, the state preceding the restoration is reinstated. Meanwhile free space for one more size of the database is required. A new database can be created from a backup and verified without affecting the original one. A disk is transferred to another device together with its data; from an unavailable device, it is restored from the latest backup after confirmation.

The agent checks the disk limit once a minute: it reports when it is exceeded but does not block writing.

### 6.5. Docker Compose

**New project → Import Docker Compose.** Each service becomes a project, volumes become persistent disks, and PostgreSQL, MySQL and Redis become managed databases if desired. The plan shows what will be created, which values are required and what is not supported, with the line number. The publication is done as a whole or cancelled.

Services are not joined into a network and do not find each other by name: specify the addresses in variables. `networks`, `links`, `privileged`, `cap_add`, `devices`, mounting host folders and the Docker socket are rejected with an explanation. `ports` is used to learn the port of the application; the port itself is not opened on the device.

### 6.6. Gradual release

In the **Deployment** section of a project a new version first receives a share of requests (for example 5, 25, 50 and 100%), and the share grows after a given time or manually. A visitor remains with one version. Requests, errors, response time and crashes are shown for both versions.

**Automatic rollback** restores the previous version if the new one crosses a threshold of server errors, response time or failed starts. The reason and the figures remain in the release history. Gradual release is not available to projects with a persistent disk.

## 7. Users and limits

The administrator invites users on the **Users** page: this creates a link with a set of sections, limits, an expiry date and a number of registrations. A user registers with the link and receives a key of their own.

| Group | Limits |
|---|---|
| Access | Hosting, computing and storage in any combination |
| Shared pool | CPU, memory and disk shared by copies of projects and running tasks |
| Hosting | Projects, copies, domains, build minutes in 24 hours |
| Computing | Tasks running and queued, CPU hours in 24 hours, own programs, video card |
| Storage | Space for files |

The **∞** mark removes a limit (`-1` in the API); 0 forbids the resource. There are presets for sites, computing, files only, all sections and no limits. Tasks and projects of users are executed only on devices with "User access" enabled, within the resource pool; when a limit is reached, tasks remain in the queue and the panel states the reason. A user without roles has access only to their own tasks, projects, files and limits.

### 7.1. Roles and permissions

A role enables a person to participate in the management of the cluster; it is assigned when an invitation is created or with the **Roles** button of a user. A role is a set of permissions made on the tab **Users → Roles**; a person can have several roles, and their permissions add up. Changes take effect immediately.

| Group | Permissions |
|---|---|
| Devices | View; connect (issue keys); revoke keys; pause; configure |
| Tasks and projects | View and manage all tasks; view and manage all projects |
| Storage | Manage storage devices and buckets; access to all files |
| Users | View; invite; limits, suspension and removal; manage roles |
| Cluster | Activity log; settings; backup |
| Full access | "Administrator": all permissions at once |

- **Seniority.** The higher a role is in the list, the more senior it is. Only roles and users subordinate to one's highest role can be managed, and only permissions held by the person can be granted. The owner of the administrator key is above all roles.
- **Only the owner** can manage the security of their own sign-in and the rule "Two-step sign-in for roles".
- **No resources of their own.** If a person has a role, the sections with limits are optional: they will only manage.
- **Suspension** of a user immediately withdraws all permissions of their roles. S3 keys are always personal and do not open files of the cluster.
- "Who" in the activity log shows whose action it is.

"Backup" provides access to the encryption key of the storage, and "Connect devices" permits the addition of computers that will receive data and code; these permissions should be granted only to trusted persons.

**Two-step sign-in for users.** Each user enables it individually on the tab **My access**: the code from an application, 10 recovery codes, personal access tokens for scripts and the termination of sessions operate in the same manner as for the owner ([section 11](#11-security)). The owner enables **Two-step sign-in for roles** on the **Roles** tab: permissions of roles then operate only for those who have configured a code, the others have only their own resources. If a person loses the phone and the recovery codes, someone with a more senior role disables two-step sign-in for them in the **Limits** window.

## 8. Programming interfaces

All requests, except data exchange between parts, are authorised with the header `Authorization: Bearer KEY` (an administrator, user or device key). With two-step sign-in on, use an access token from **Settings → Security** instead of the administrator key.

### 8.1. Command line

```text
cluster main    [options of Main]            section 9.1
cluster worker  -server URL -name NAME [options of the device]   section 9.2
cluster gateway -controllers URL,URL [options of the gateway]    section 9.5
cluster key                                  a new random key
cluster settings [-name NAME] [-public-url URL] [-apps DOMAIN] [-setup-done]   cluster settings
cluster run     FILE.yaml | template:ID [-p NAME=VALUE] [-params FILE.json] [-name NAME]
                [-project FOLDER] [-trial N] [-check] [-wait] [-id-only]
cluster check   FILE.yaml | template:ID      check without running
cluster export  ID [-json] [-o FILE]         description of a task or chain
cluster templates [TEXT]                     available templates
cluster plugin COMMAND                       plugins: check, pack, list, install, update… (docs/plugins.md)
cluster logs    ID [-part N]                 log
cluster redo    ID [-stage STAGE] [PART…]    repeat parts; without names, those not done
cluster submit  [options of the task]        one task without a description (section 9.3)
cluster status | version
cluster download -id ID
cluster storage ls | put | get | mv | cp | rm | mkdir | sync | import | link   (section 5.5)
```

The server and the key are taken from the variables `CLUSTER_SERVER` and `CLUSTER_ADMIN_TOKEN` (for a user, the key of that user). Examples:

```powershell
.\cluster.exe submit -mode distributed -profile stats -input blocks.txt -cpu 4 -memory-mib 1024 -part-mib 256 -merge json
.\cluster.exe submit -program primes.zip -command "python -m primes.main" -mode distributed -input ranges.txt -merge sum -cpu 16 -memory-mib 8192
```

`cluster run` checks the description and then sends the program given in `program.file`: a script, archive or folder. A folder is packed without `.git`, `venv`, `node_modules`, caches and files resembling secrets (`.env`, keys, `credentials.json`); the command lists their names. Additional exceptions are taken from `.gitignore` and `.orbitaignore`; a line `!name` in `.orbitaignore` includes the file in any case. Lists and ranges are passed as JSON: `-p 'rate=[0.1,0.01]'`, `-p 'frames={"from":1,"to":24}'`. If the task fails with `-wait`, the command exits with code 1.

For a series of separate tasks (`mode: separate`) `-wait` waits for all and prints the results in the order of values; an error of one of them results in code 1, but only after the others finish. `-id-only` prints the IDs of all tasks. If the description creates only a schedule (`later: true`), the command prints the ID of the schedule and does not wait.

```powershell
.\cluster.exe check examples\task.yaml -p epochs=5
.\cluster.exe run examples\sweep.yaml -wait
.\cluster.exe run template:orbita-images-en -p folder=Photos -trial 1 -wait
```

### 8.2. Python SDK

`sdk/orbita.py` (Python 3.10+) distributes computations from a script:

```python
from orbita import Cluster

def square(x):
    return x ** 2

cluster = Cluster()  # CLUSTER_SERVER and CLUSTER_ADMIN_TOKEN
print(sum(cluster.map(square, range(1_000_000), cpu=8, memory_mib=2048)))
```

Descriptions run by the same rules as from the command line:

```python
cluster.check("task.yaml", {"epochs": 5})["Text"]        # the plan, nothing is run
job = cluster.run("task.yaml", {"epochs": 5}, wait=True)  # a file, text, dict or "template:ID"
cluster.run(spec, project="./app")                        # a project folder instead of program.file
print(cluster.export(job["ID"]), cluster.logs(job["ID"]))
cluster.logs(job["ID"], to="task.log")                    # a long log straight to a file; if it breaks off, the former file stays
```

Errors in a description are reported by the exception `SpecError` with a list `errors`. A repeat with the same `request_id` creates nothing and returns the former answer; another request with the same key is rejected.

`run` returns the ID of a task or chain, a list of IDs for a series of separate tasks, and the ID of the schedule for a description containing only a schedule (also with `wait=True`, since no waiting is required). With `wait=True` a series returns `{"State", "Runs", "Outputs"}` in the order of values. If a task of the series fails, `SeriesError` with a list `runs` is raised after all tasks have finished. `timeout` is common for the whole series. Within a program (with `orbita.py` placed next to it):

```python
from orbita import Progress, Checkpoint
progress, checkpoint = Progress(), Checkpoint()
if checkpoint.restored: ...                      # folder with the latest ready checkpoint
progress(0.5, step="epoch 5", loss=0.12)
with checkpoint.save() as folder: ...            # ready when the block ends without an error
progress.result("model.bin")                     # a file to the storage
```

For split work ([4.13](#413-splitting-work-with-a-program)) there are `Split` and `stream`:

```python
from orbita import Split, stream
split = Split()
split.part("001", {"from": 0, "to": 10}, weight=10, cpu=2)  # the splitting stage
split.write()
part = Split.read()                    # processing a part
for r in Split.results(): ...          # merging: r["id"], r["output"], r["files"]
Split.redo(["001"], "file is damaged") # send parts back to be repeated
url = stream()                         # address of a file from environment.streams
```

`cluster.redo(chain, ["001"], stage="encode")` repeats parts from a script.

Outside a cluster these classes do nothing; therefore, the program also works locally. A full example is `examples/project`.

Simple functions of one integer argument (constants, addition, subtraction, multiplication, power) are translated into a built-in WebAssembly module. For arbitrary logic pass the name of a profile (`cluster.map("stats", ["1 2", "3 4"])`), a module (`Path("examples/sum.wasm")`) or a program archive with a command (`cluster.map(Path("primes.zip"), inputs, command="python -m primes.main")`). The options `cpu`, `memory_mib`, `disk_mib`, `retries`, `priority`, `inflight` and `timeout` control the run; `cluster.download(id)` and `cluster.priority(id, value)` work with a single task. The class `Mesh` is described in [4.8](#48-data-exchange-between-parts).

### 8.3. HTTP API of the panel

| Path | Purpose |
|---|---|
| `POST /submit` | Create a task (JSON or multipart with a file of input data) |
| `POST /status`, `POST /events` | State of the cluster; `/events` is a stream of events, with `?delta=1` only changes are sent after the first state; with `Accept-Encoding: gzip` the stream is compressed |
| `POST /action` | Actions: `detail`, `why`, `cancel`, `hold`, `release`, `priority`, `repeat`, `repeat-failed`, `continue`, `delete`, `purge`, `schedule`, `schedule-preview`, `schedule-update`, `schedule-run`, `schedule-pause`, `schedule-resume`, `schedule-delete` and the administrator's actions with devices (`configure`, `pause`, `resume`, `issue`, `revoke`, `trust`, `untrust`, `device-rules`, `bench`, `group`), `cluster-settings`, `audit` |
| `POST /plan` | Plan of a task in the `/submit` format without creating it: runs, devices, reasons for refusal |
| `POST /work` | Descriptions and everything around them, field `Action`: `launch` (with `Check` or `Trial`), `relaunch`, `parse`, `format`, `export`, `module`, `git`, `schedule`; `templates`, `template`, `template-*`, `diff`; `chain`, `chain-*` (including `chain-answer`, a decision: `Stage`, `Output` with the value `yes` or `no`, `Note`), `launch` with the field `Only`, a run of one stage on the data of the run `From`; `secrets`, `secret-*`; `rules`, `rule-*`; `logs`, `log-file` (with `Format: "text"`, a stream of plain text), `log-link` (a link to download the log), `attempts`, `series`, `projects`, `compare`, `report`; `syncs`, `sync-*`; `life`, `life-*`. Errors in a description are returned with code 422 and a list `Errors` (`Line`, `Field`, `Text`) |
| `POST /work`, `plugin-*` and `github-*` | [Plugins](https://github.com/nnveter/orbita/blob/v1.14.0/docs/plugins.md#command-line-and-api) and GitHub connections |
| `POST /work/hook/ID` | Address of an event rule, authorised with the rule key, repeats are cut off by `Idempotency-Key` |
| `POST /hosting/keep`, `/hosting/compose` | Databases, disks and backups; plan and publication of a Compose file |
| `POST /download` | The full result of a task |
| `POST /work/program` | Upload a program in parts: `file`, `offset`, `upload`, `done` |
| `POST /storage/list` | A page of the file list, field `List`: `Section`, `Folder`, `Query`, `Exts`, `Sort`, `Deep`, `Offset`, `Limit` |
| `/storage/upload`, `/storage/files`, `/storage/file`, `/storage/preview`, `/storage/update`, `/storage/link`, `/storage/delete` | Storage |
| `/hosting/*` | Hosting, users, invitations |
| `GET /metrics` | Prometheus metrics: the administrator key, an access token or the permission to view devices |
| `GET /healthz` | Version of Main and type of database, without authorisation |
| `GET /backup` | Backup of the state, the "Backup" permission |
| `POST /auth/login`, `/auth/*` | Two-step sign-in (administrator key and code → session), setting up the code, recovery codes, access tokens, signing out on all devices |

Error texts and other messages are returned in the language of the `Accept-Language` header, see [3.1](#31-language).

### 8.4. GA4GH TES

Main implements GA4GH Task Execution Service 1.1 at `/ga4gh/tes/v1/`: `GET /service-info`, `POST /tasks`, `GET /tasks` (`name_prefix`, `page_size`, `page_token`, `view`), `GET /tasks/{id}`, `POST /tasks/{id}:cancel`. A TES task runs as a container image: one executor, command, working directory, variables, stdin, input files (contents or URL), output files (saved to the storage and listed in `logs[].outputs` with addresses `orbita://storage/ID`) and the resources `cpu_cores`, `ram_gb`, `disk_gb` are supported. Volumes and several executors are not.

## 9. Reference

### 9.1. `cluster main`

| Option | Default | Purpose |
|---|---|---|
| `-listen` | `127.0.0.1:8080` | HTTP address; Main works behind a reverse proxy with TLS |
| `-url` | `ORBITA_CONTROLLER_URL` | Address of this Main for gateways, for example `https://main-a.example.net` |
| `-ha` | off | Await the PostgreSQL lock and restore assignments. Requires a shared state folder |
| `-state` | `jobs.json` | Source for the one-time move to PostgreSQL. Results, the log and the storage buffer are kept next to it |

### 9.2. `cluster worker`

| Option | Default | Purpose |
|---|---|---|
| `-server` | `CLUSTER_SERVER` | Address of Main |
| `-name` | computer name | Unique name of the device (`auto` is the computer name with a random tail) |
| `-cpu`, `-memory-mib` | 1, 512 | Resources to offer; `max` is all except a reserve |
| `-disk-mib` | `max` | Disk of the working folder to offer |
| `-work-dir` | user cache folder | Working folder: runs, builds, cache, parts of the storage |
| `-profiles` | — | JSON file with programs of the device |
| `-gpus` | — | Video cards: numbers or manufacturers separated by commas, `discrete` or `all` |
| `-gpu` | off | The same as `-gpus 0` |
| `-sync-dir` | — | Folder the panel may synchronisation: `name=path`, can be repeated |
| `-bench` | on | A short speed test after the first connection |
| `-allow-code` | off | Uploaded code, builds, container images |
| `-allow-hosting` | off | Hosting projects |
| `-allow-docker` | off | Container projects and image tasks |
| `-host-listen`, `-host-public` | — | Direct access of Main to a hosting device |
| `-storage` | on | Storing parts of files |
| `-peer` | off | Allow outgoing connections to send encrypted parts |
| `-peer-listen` | — | Address for incoming TLS connections, enables `-peer` and requires storage |
| `-peer-relay` | off | Allow passing on parts of other agents through `-peer-listen` |
| `-mesh-listen` | — | HTTP address of the Mesh coordinator behind an HTTPS proxy |
| `-labels` | — | Device labels separated by commas |
| `-hwid` | automatic | Identifier of the physical computer |
| `-wait` | `5s` | How long one request waits for new work |
| `-detach` | off | Windows: run in the background, the log is `agent.log` next to the program |
| `-auto-update` | on | Update the agent automatically to the version of Main |

### 9.3. `cluster submit`

`-cpu`, `-memory-mib`, `-disk-mib`, `-timeout`, `-retries`, `-priority`, `-target`, `-gpu`, `-gpu-vendor`, `-name`; type of task: `-program` with `-command`, `-profile`, `-wasm`, `-pattern` (with `-matches`), by default computing π (`-steps`); data: `-input` (a file), `-dataset` (a storage file); distribution: `-mode auto|single|distributed`, `-part-mib`, `-parts`, `-merge json|lines|sum`.

### 9.4. Environment variables

| Variable | Where | Purpose |
|---|---|---|
| `CLUSTER_ADMIN_TOKEN` | Main, CLI, SDK | Administrator key (in the CLI and SDK also a user key) |
| `CLUSTER_WORKER_TOKEN` | agent | Device key or shared token (on Main, an optional shared key for compatibility) |
| `CLUSTER_SERVER` | agent, CLI, SDK | Address of Main |
| `ORBITA_LANG` | Main, agent, CLI, SDK | Language of commands and logs: `en` or `ru`, by default that of the system. On Main also of notifications and of the folders it creates, by default Russian ([3.1](#31-language)) |
| `ORBITA_PEERS` | Main | Addresses of listening devices as `name=IP:port` separated by commas. Exchange between agents is off by default |
| `ORBITA_MESH_PEERS` | Main | Trusted Mesh nodes as `name=https://address` separated by commas |
| `CLUSTER_GATEWAY_TOKEN` | Main, gateway | A separate secret of gateways, 32–256 characters |
| `ORBITA_CONTROLLERS` | gateway | Addresses of controllers separated by commas for `cluster gateway`. The option `-controllers` takes precedence |
| `ORBITA_GATEWAY_URL` | gateway | Public address of the gateway, the same as `-public`. Hosting agents use it to connect themselves |
| `ORBITA_GATEWAYS` | hosting agent | Addresses of gateways for outgoing tunnels, separated by commas |
| `ORBITA_DATABASE_URL` | Main | PostgreSQL connection string, required. Docker Compose sets it automatically. See [section 2.6](#26-postgresql-and-moving-from-json) |
| `ORBITA_TRUSTED_PROXIES` | Main | Proxies Main trusts in the header `X-Forwarded-For`: addresses and networks separated by commas, the word `gateway` is the gateway of the container. A proxy on the same computer is always trusted. Docker Compose sets `gateway`; if the port of Main is open not only on `127.0.0.1`, specify the address of the proxy instead |
| `ORBITA_REPAIR_MIBPS` | Main | Speed of restoring and balancing in MiB/s. 64 by default, 0 removes the limit. For a local start set it in `main.env` and run `start.cmd` again |
| `ORBITA_HOSTING_DOMAIN` | Main | Domain for subdomains of projects (the value in the cluster settings takes precedence) |
| `ORBITA_GITHUB_API` | Main | Address of the GitHub API (for GitHub Enterprise and tests) |
| `ORBITA_GITHUB_WEB` | Main | Address of the GitHub site (for GitHub Enterprise) |
| `ORBITA_ACME_DIRECTORY` | gateway | ACME directory instead of Let's Encrypt |
| `ORBITA_GATEWAY_HTTPS`, `ORBITA_GATEWAY_HTTP` | agent with a gateway | Addresses on which the gateway accepts visitors: `:443` and `:80` by default |
| `ORBITA_HOST_ADDRS` | agent in a container | Addresses of the computer separated by commas: they are not visible from a container |
| `ORBITA_WEB_DIR` | Main | Panel folder to develop it without rebuilding |
| `ORBITA_WORK_DIR` | agent | Working folder (`/data` in the image) |
| `ORBITA_HWID` | agent | Identifier of the physical computer |
| `ORBITA_AGENT_DIR` | Main | Folder with agent executables to give to devices |
| `CLUSTER_ADMIN_TOKEN_OLD` | Main | Previous administrator key, for one start after its change |
| `ORBITA_MASTER_KEY`, `ORBITA_MASTER_KEY_OLD` | Main | Master key of at least 32 characters and the previous one when it changes (section 11) |
| `ORBITA_RESET_SECRETS` | Main | `yes` starts without the saved secrets when their key is lost |
| `ORBITA_BACKUP_PASSWORD` | Main | Password of the daily backups; the administrator key by default |
| `ORBITA_CGROUPS` | agent | `on` limits programs with cgroup v2 without `Delegate=yes` |
| `ORBITA_CONTAINER_RIGHTS` | agent | `docker` leaves containers the default rights of Docker |
| `ORBITA_ISOLATION` | agent | `auto` or `on` isolates programs without a container on Linux (section 11) |
| `ORBITA_ISOLATION_HIDE`, `ORBITA_TASK_USER` | agent | Additional hidden paths; the user of programs when the agent runs as root |
| `ORBITA_STATE_MIRROR` | Main | `on` is the same as `-state-mirror`: every controller has a folder of its own |
| `ORBITA_RELEASE_KEY` | build | Private key for `cluster sign-agents` |
| `ORBITA_ADMIN_2FA` | Main | `off` disables two-step sign-in at start (to regain access, section 11) |

### 9.5. `cluster gateway`

| Option | Default | Purpose |
|---|---|---|
| `-controllers` | `ORBITA_CONTROLLERS` | Addresses of controllers separated by commas |
| `-public` | `ORBITA_GATEWAY_URL` | Public address of the gateway, hosting agents connect to it |
| `-listen` | `127.0.0.1:8081` | Address of the gateway |
| `-certificates` | — | Folder of certificates: the gateway itself responds over HTTPS and obtains Let's Encrypt certificates |
| `-listen-http` | `:80` | With `-certificates`: HTTP address from which visitors are sent to HTTPS |
| `-stale` | `2m` | How long the last known routes remain valid without controllers |

## 10. Operation

### 10.1. Maintenance

Cluster settings are in the **Settings** section of the panel and apply without a restart: the name and public address, the project domain, default copies and part size, the number of versions, time in trash, the schedule of integrity checks, sleep of projects, how long task history is kept, the disk encryption rule. Access keys and the listening address are set when Main is started.

```bash
journalctl -u orbita-main -f                  # Main as a service
docker logs -f orbita-main                    # Main in Docker
sudo ./install.sh                             # update from a new bundle
```

The queue can contain up to 1,000,000 waiting and running tasks and parts (**Settings → Limits**); finished tasks are not limited and are deleted after the time in the settings (30 days in new clusters, an update does not change the setting) or with the "Clear the history" button.

### 10.2. Backups

Download a backup in **Settings → System**: it has the state of Main (tasks, placement of parts, users, settings) and **the encryption key of the storage**. Without the key, encrypted data cannot be restored after the loss of the server; the backup should be stored separately from it. Task results (`jobs.json.out.*`), logs and the storage buffer are next to the state file (`/var/lib/orbita` or the volume `orbita_queue`). The data of the storage is on devices and in connected buckets; to keep it safe, use several copies on different computers.

**Daily backup.** Once a day Main saves its encrypted state to the folder `jobs.json.backups`, checks that the copy opens and keeps the last 7. A copy on the same server is of no help if the server is lost: select a connected bucket in **Settings → System → Bucket for backups**. The password is set with `ORBITA_BACKUP_PASSWORD`; without it a copy opens with the administrator key that was current when it was made, so store the key separately. A notification and the metric `orbita_backup_last_success_timestamp_seconds` report failures. Task results and logs are not included.

This command turns a `.backup` file into JSON and checks that it is whole:

```sh
ORBITA_BACKUP_PASSWORD='…' cluster backup-open orbita-2026-12-28-030000.backup jobs.json
```

Test a restore on a separate empty database at least once a quarter. For a quick return of the whole database also use `pg_dump`.

**Restoring from JSON.** Stop Main and save the current state separately. Prepare an empty PostgreSQL schema, place a current backup from the panel at the `-state` path and move the previous marker `jobs.json.postgres` to an archive. Start Main with a connection to the prepared schema. A schema already containing data takes precedence over the file. Verify the catalogue and the availability of files before work is resumed. An old snapshot may lack records of parts uploaded later.

### 10.3. Monitoring

`GET /metrics` (with the administrator key, an access token or the key of a user who may view devices) provides Prometheus metrics: devices, their resources and load, tasks by state, counters of polls, results, errors, retries, timeouts, submissions, copies of slow parts, the time and size of queue writes.

```yaml
scrape_configs:
  - job_name: orbita
    scheme: https
    authorization:
      credentials_file: /etc/prometheus/orbita-admin-key
    static_configs:
      - targets: ['cluster.example.com']
```

Alerts are also sent without Prometheus: in **Settings → Notifications**, specify an address of Slack, Discord, Mattermost or Telegram. Main reports failed tasks, devices that have not responded for more than two minutes, low space on its own disk and unavailable data.

### 10.4. Reliability

- Agents continue working while Main restarts; Main assigns their tasks and copies of projects to them again.
- Tasks run with reduced priority; intensive computations therefore do not interfere with Main, the agent and sites on the same computer. A copy of a site that stops answering checks in time but still works keeps getting visitors; if it is silent for more than 4 minutes, the agent restarts it.
- An agent waits for new work up to 5 seconds in one request; therefore, tasks start without a polling delay.
- Agents of a new version are compatible with Main of the previous version and vice versa; an agent rejects a task of an unknown type and indicates that an update is required.
- **Slow database.** Main does not hold the queue while PostgreSQL writes: a separate writer saves changes of tasks, and the answer to a request is sent only after the change is written. When the database is slow, only requests that change something take longer; sites, the panel and status requests keep working. If a change cannot be written, the request receives an error and Main restarts from the last written state. Metrics: `orbita_database_waiting_changes`, `orbita_database_write_max_seconds`.
- **Order of updates.** One device of each platform is updated first. After it has worked for 5 minutes the others follow, at most a fifth at a time. If the first two devices do not come back, the update stops and a notification is sent. An agent starts the downloaded file on trial before the replacement; if the new version fails to reach Main in four starts, the agent restores the previous one and does not install that build again. Returning after a failed start requires that a service, or on Windows the previous process, starts the agent again.
- **Crash of Main.** The reason is kept in `jobs.json.crash.last` and sent as a notification after the restart. After three crashes within 10 minutes the start is delayed.
- **Notifications of tasks** are marked as sent after delivery. When Main restarts, a message may arrive twice: tell events apart by `subject`.
- **Updating agents.** Main provides agents with the checksum of the current agent for their system. An agent of another build, at a moment without running tasks, downloads the new version from Main, checks the checksum, stops the services it hosts and restarts with the same options (on Linux in the same process, on Windows in the same console). Agents in containers are updated with the image; if an agent is not permitted to write to its folder, the panel offers to update it manually. Automatic updates are disabled in "Settings" or with `-auto-update=false`.

## 11. Security

- **Keys.** The administrator key provides full access and is not sent to devices. Device keys are issued for each device separately or as a shared token for several and are revoked in the panel. The holder of a shared token can connect any device; therefore, keep it like a password. Main has only hashes. User keys are kept on Main as hashes.
- **Two-step sign-in.** **Settings → Security** enables two-step sign-in for the administrator: besides the key, a six-digit code from an authenticator application is required (TOTP, RFC 6238: Google Authenticator, Microsoft Authenticator, Aegis and others). The application is connected with a QR code or by entering the key manually; 10 single-use recovery codes are issued. After that the administrator key is not accepted anywhere without a code: neither in the panel nor in the HTTP API, `/metrics`, `/backup`, WebDAV and the command line. The panel exchanges the key and the code for a session (12 hours); a code is accepted once, and after five wrong codes in 5 minutes sign-in is paused. For scripts, the CLI, SDK, Prometheus and WebDAV create **access tokens** (`ot_…`): they are used instead of the administrator key (`CLUSTER_ADMIN_TOKEN`, the WebDAV password), are kept on Main as hashes, are revoked one by one and cannot manage security. "Sign out on all devices" ends the other sessions of the panel. If the phone and the recovery codes are lost, start Main once with the variable `ORBITA_ADMIN_2FA=off`, which turns two-step sign-in off, and then remove the variable. Changing the administrator key ends all sessions and invalidates the secret of the application (the recovery codes remain).
- **Code on devices.** Uploaded code, builds, images and projects run with the rights of the agent. Enable `-allow-code`, `-allow-hosting` and `-allow-docker` only on trusted devices; access to Docker is equal to administrator rights on the host. Open to users those devices where the agent runs in a container or under a separate account.
- **Scripts in WebAssembly** run even without `-allow-code`: the interpreter works in the wazero runtime, sees only the folder of the task, the files next to the program and the result folder, has no access to the network and starts no programs. The amount written is limited by the disk resource of the task, or 1 GiB without it. Main and the agent verify the runtimes by checksum.
- **HTTP requests of chains** are sent by Main. A request of a user does not reach addresses inside the network; a request with a secret neither changes the server address nor follows redirects to another server.
- **Limits of programs on Linux.** Programs and sites without a container are limited in CPU, memory and number of processes with cgroup v2 if control of the groups is delegated to the agent service. New installations enable this; in an existing service add `Delegate=yes` to the `[Service]` section, run `systemctl daemon-reload` and restart the agent. A program that exceeds its memory is stopped.
- **Containers of tasks and sites** start with `no-new-privileges` and without the rights `NET_RAW`, `MKNOD`, `AUDIT_WRITE`, `SETFCAP`. If an image needs them, set `ORBITA_CONTAINER_RIGHTS=docker` for the agent.
- **Isolation of programs on Linux.** With `ORBITA_ISOLATION=auto` or `on`, programs, builds and sites without a container write only to the folders of their task and to temporary folders, cannot read the files of the agent and private folders of the user (`~/.ssh`, `~/.aws`, `~/.config` and the like) and cannot see the memory of other processes. If the agent runs as root, a program gets a separate user without rights (61234 or `ORBITA_TASK_USER`). This requires kernel 5.13 with Landlock and a work folder this user can reach, for example `/var/lib/orbita-agent` and not the home folder of root. `on` does not start a program when isolation is unavailable, `auto` starts it as before. New installations enable `auto`; existing agents do not change, because their tasks may write to other folders. `ORBITA_ISOLATION_HIDE` adds hidden paths, separated by colons. The device card shows the state. Network and sockets are not restricted: do not keep the agent in the `docker` group if it runs foreign code without a container.
- **The key of an agent** is not passed to the programs it starts, and on Linux it is also hidden from programs of the same user. There is no isolation on Windows and macOS: run foreign code there only in containers.
- **Keys at rest.** Secrets are encrypted with a data key, and the data key with the administrator key or the master key. To change the administrator key, start Main once with the new key in `CLUSTER_ADMIN_TOKEN` and the previous one in `CLUSTER_ADMIN_TOKEN_OLD`, then remove the second variable. Main does not start with a key that does not fit. If the previous key is lost, `ORBITA_RESET_SECRETS=yes` starts Main without the saved secrets: they and two-step sign-in must be set up again.
- **Master key.** By default the storage key lies unencrypted in PostgreSQL, so a copy of the database together with the data reveals the files. `ORBITA_MASTER_KEY` (create it with `cluster key`) encrypts it; earlier versions of Main do not open such a database. Store the master key separately: without it and without a backup the data cannot be restored. It is changed or given up with `ORBITA_MASTER_KEY_OLD`. In `-ha` mode the key is the same on all controllers.
- **Signed updates.** Agents built with a public release key install only signed updates, even if Main has been compromised. `cluster release-key` creates the pair. In GitHub save `ORBITA_RELEASE_PUBLIC_KEY` as a variable and `ORBITA_RELEASE_KEY` as a secret of the `release` environment. Losing the private key means updating all agents manually. Without these values builds work as before, unsigned.
- **Secrets of tasks and projects** are encrypted on Main with the data key and are sent only to trusted devices for the time of a run. Replacing values in the log is an additional safeguard: a program can print a secret in a changed form.
- **Templates.** Approval of a version permits users without the right to execute custom code to run its code. Verify the code and the devices before approving.
- **Plugins.** Installing a plugin confirms particular contents by SHA-256 and its permissions. Pages of plugins work in a frame without an origin and network, containers without rights in the system. Programs without a container are executed with the privileges of the agent and only on trusted devices; only plugins of trusted authors should therefore be installed. [More](https://github.com/nnveter/orbita/blob/v1.14.0/docs/plugins.md#security)
- **Isolation of users.** A user without roles has access only to their own tasks, projects and files; their tasks and data are placed only on devices with "User access" enabled. Users' projects at `/s/name/` receive the header `Content-Security-Policy: sandbox`; for full isolation, `ORBITA_HOSTING_DOMAIN` is recommended.
- **Transport.** Agents require HTTPS; HTTP is allowed only for addresses of this computer. GitHub tokens are stored encrypted; a webhook is checked by its HMAC signature.
- **Proxy.** Paths of agents: `/poll`, `/module`, `/engine`, `/input`, `/config`, `/agent/*`, `/hosting/sync`, `/hosting/tunnel`, `/hosting/code`, `/hosting/artifact`, `/hosting/buildlog`, `/storage/tunnel`, `/storage/blob`, `/storage/output`, `/mesh/*`. Paths of users: `/`, files of the panel, `/s/*`, `/hosting/*`, `/status`, `/events`, `/submit`, `/action`, `/download`, `/storage/*`, `/ga4gh/tes/v1/*` and project addresses. Other paths (including `/metrics`) can be restricted to a list of administrative addresses.
- **Data.** Files, code and builds in the storage are encrypted with keys of their parts; a device receives the keys only of the parts it processes. While code runs, it is on the disk of the device in unencrypted form, as with any program; the rule "Only encrypted disks" in the settings sends code only to devices with BitLocker, FileVault or LUKS. The administrator of Main has access to all data.

## 12. Limitations

| Parameter | Value |
|---|---|
| Tasks and parts in the queue; one task may have as many parts | 1,000,000, can be changed |
| Parts of one file in the storage | 512, can be changed; large files are split into larger parts |
| Uploaded program, WASM module, project folder from the CLI and SDK | 1 GiB, can be changed; sent in parts |
| Program after unpacking, checkpoint | 4 GiB each, can be changed |
| Repository archive / build result / archive of a retention rule | 1 / 2 / 20 GiB, can be changed |
| Log of one attempt | 8 MiB, up to 1024 in **Settings → General**; over the limit only the beginning is kept |
| Output on the task card and values of chain stages | the first 64 KiB; the full output is saved as a file |
| Source files of a program in a description | 100; 512 KiB for the whole description |
| Nesting depth of chains | 5 |
| Answer to an HTTP request of a chain | 1 GiB when saved to a file, otherwise the first 64 KiB |
| Manifest of parts | 16 MiB |
| Message of the exchange between parts | 8 MiB |

Values marked "can be changed" are in **Settings → Limits**.

- The memory of different computers is not combined: a task must fit on one device, and large computations are divided into parts by the algorithm.
- Main loads the catalogue of files and parts from PostgreSQL to memory at start. With a large catalogue consider the size of the metadata, the reverse index and more memory for exporting a backup. The contents of files are not in this cache.
- Lists of files are supplied in pages to the panel, attached folders and synchronisation. A folder opens in several milliseconds with any number of files in other folders: Main keeps an index of folders, about 80 MiB of memory per million files. Search, the trash and the filter by type traverse the entire list, which requires about 0.2 s with a million files. Totals are counted again once in several seconds. Mass renaming, clearing the trash and changing the number of copies require a traversal of the catalogue in memory.
- Without additional configuration, the traffic of sites, files and Mesh passes through Main. Exchange between agents can be enabled, Mesh moved to an agent and requests directed through gateways. A working controller is required to distribute permissions and renew assignments.
- Data exchange between parts is meant for synchronisation and passing parameters, not for heavy transfer of large amounts (as MPI over a fast network).
- AMD, Intel and Apple cards were checked only on samples of system data, not on real hardware. On Windows and macOS only NVIDIA can be passed to a container (Docker Desktop on Windows); for the rest an agent without a container runs the task.
- Integrated video cards use the memory of the computer; therefore, their amount is an estimate. The memory of discrete Intel cards on Linux may be unknown, and sensors depend on the driver.
- The variables restrict CUDA, ROCm and oneAPI. Programs that use Vulkan, OpenGL, DirectX and Metal select a card themselves, by `CLUSTER_GPU_BUS` or `CLUSTER_GPU_NAMES`.
- The scheduler accounts for video memory but does not limit the program itself: it learns its share from `CLUSTER_GPU_MIB`. The Alpine base image does not support GPUs.
- Hosting takes HTTP and WebSocket. Databases and other TCP services are not published outside. No private network exists between applications.
- The storage catalogue is attached as a file system only on Linux with FUSE, on other systems files are copied before and after the run.
- Android: containers, databases and the video card are not available; the "power" and "Wi-Fi" conditions require an updated Orbita application and do not work in Termux. The browser extension runs only WebAssembly, scripts in JavaScript of a single file, text search and the computation of π.
- A plugin: an archive of up to 64 MiB, up to 256 MiB unpacked, up to 5000 files. Other limitations are in the [guide](https://github.com/nnveter/orbita/blob/v1.14.0/docs/plugins.md#limitations).
- Conversion to WebAssembly supports only JavaScript and Python, without the network, libraries and threads; the other limits are listed in [section 4.2](#conversion-to-webassembly).
- A GitHub rule polls the branch once a minute.
- Traffic statistics are kept for 24 hours.
- Resources of programs are limited by a Job Object on Windows, by options of the container in Docker and by cgroup v2 on Linux if it is delegated to the agent. On macOS a program is itself responsible for keeping to its resources.
- Distributed video processing does not carry over HDR10+ and Dolby Vision profile 7 metadata (HDR10 is kept), does not separate the fields of interlaced video and does not process files without timestamps in parts. The part length is selected once, during the analysis, by the number of places on devices and not by their speed. A break in MPEG-TS and other files without an index is noticed only by read errors.

## 13. Comparison with other systems

| Feature | Similar systems | Orbita |
|---|---|---|
| Task arrays, parameter sweeps | Slurm job arrays, HTCondor, Ray Tune | Lists, ranges, combinations and tables of parameters, comparison of runs |
| Processing data where it is stored | Hadoop/HDFS, Spark | Distributed storage, scheduling by parts |
| MapReduce | Hadoop, Spark | Merging parts and a reduction by a program |
| OCI containers | Kubernetes Jobs, Nomad, Argo | Image tasks |
| Dependencies | Slurm, Airflow, Argo Workflows | Chains of stages with conditions, "Start after", passing results |
| Schedules and events | Kubernetes CronJob, Airflow, Nomad | cron, new files, GitHub, HTTP requests |
| Placement constraints | Nomad, Kubernetes nodeSelector | Labels, device, OS |
| Resources | Slurm, Kubernetes | CPU, memory, GPU, disk |
| Priorities and quotas | Slurm, HTCondor | Priorities, fair sharing, user limits |
| Output files | Slurm, Kubernetes, TES | `CLUSTER_OUTPUT` and the storage |
| Repeating slow parts | Spark, Hadoop | A copy of the part on another device |
| Simultaneous start and exchange | MPI, Ray collective | Barrier, allreduce, gather, shared dictionary |
| Notifications | Argo Events, Airflow | CloudEvents |
| Standard API | Funnel, TESK | GA4GH TES 1.1 |
| Observability | Prometheus | Metrics, live logs, activity log |

## 14. Development

### 14.1. Building and tests

```powershell
powershell.exe -NoProfile -File .\build.ps1      # WASI example, tests, binaries for all platforms, Docker image, TAR
go test ./...                                    # Go tests
python -B -m unittest discover -s sdk            # SDK tests
```

For PostgreSQL integration tests specify the address of a separate test database in `ORBITA_TEST_DATABASE_URL` and run `go test -count=1 -run '(?i)postgres' .`. `ORBITA_NPM_TEST=1` checks the installation of npm libraries; `ORBITA_TEST_WASM_PYTHON` is the path to the archive of CPython for WASI, used to test Python in WebAssembly. Tests with a real Docker run with the variable `ORBITA_DOCKER_TEST=1`, MySQL also with `ORBITA_DOCKER_MYSQL=1`. Attaching folders is tested on Linux with `/dev/fuse` and the `SYS_ADMIN` right, otherwise the test is skipped. GitHub Actions runs gofmt, go vet, tests with the race detector on Linux, tests on Windows, PostgreSQL 17 checks, SDK tests on Python 3.10 and 3.13, a check of the panel's JavaScript and a build of the image. To edit the panel without rebuilding, start Main with `ORBITA_WEB_DIR` pointing to the `web` folder.

`go run ./android` builds the Android application from `bin/cluster-android-arm64` and the sources in `android/app`; it requires the Android SDK (build-tools and any platform) and JDK 11 or newer, Gradle is not required. Without them, `build.ps1` skips this step if `bin/orbita.apk` does not yet exist, and the panel offers only Termux. The signing key is created at the first build in `~/.orbita/android.jks` (another file is set with `ORBITA_ANDROID_KEYSTORE`, the password with `ORBITA_ANDROID_KEYSTORE_PASSWORD`). Keep a copy of it: an application signed with another key cannot be installed over the former one.

**Releasing a version.** GitHub Actions builds and publishes a release ([release.yml](https://github.com/nnveter/orbita/blob/main/.github/workflows/release.yml)):

1. Change the version in `queue.go`, in the image tags `local/cluster-node` and in the guides, describe the changes in `docs/releases/vVERSION.md` and merge everything into `main`.
2. Assign a tag to this commit and push it: `git tag v1.14.0 && git push origin v1.14.0`.

Then all CI checks run, the programs, the Android application, the Docker image and a ZIP with a checksum are built, and the release appears. If the tag does not match the version, is not on `main` or has no description, the release stops. The Android signing key is in the secret `ANDROID_KEYSTORE_BASE64` of the environment `release`, available only to tags `v*`. A manual run builds a trial bundle with a temporary key and publishes nothing.

The modules in `kernels` are rebuilt with Clang:

```sh
clang --target=wasm32 -O3 -nostdlib -Wl,--no-entry -Wl,--export=_start -Wl,--strip-all -o kernels/pi.wasm kernels/pi.c
clang --target=wasm32 -O3 -nostdlib -Wl,--no-entry -Wl,--export=_start -Wl,--strip-all -o kernels/map.wasm kernels/map.c
```

### 14.2. Structure of the source

| Files | Contents |
|---|---|
| `main.go` | Commands and starting Main and the agent |
| `controller.go`, `gateway.go`, `gatewayfile.go`, `meshpeer.go` | Choice of the active Main, restoring assignments, gateways of hosting and files, the Mesh coordinator on a device |
| `queue.go`, `jobindex.go`, `api.go`, `distributed.go`, `input.go` | Queue, scheduler, actions with tasks, distributed tasks, input data |
| `android/` | The Android application and its build |
| `server.go`, `panel.go`, `events.go`, `proxies.go`, `auth.go`, `errors.go` | HTTP API routes, files of the panel, the state stream, trusted proxies, two-step sign-in and access tokens, errors |
| `i18n.go`, `lang/`, `lang_*.go` | Languages: catalogues of translations, translation of the panel, messages, templates and installers |
| `settings.go`, `installer.go`, `qr.go`, `update*.go`, `detach*.go` | Cluster settings and backup, installers of devices, QR codes, updating and background start of the agent |
| `worker.go`, `execution.go`, `program.go`, `agentcfg.go`, `disk*.go`, `usage*.go`, `limits_*.go`, `prio_*.go`, `proctree.go`, `groupuse_*.go`, `resolver_android.go` | Agent: polling, running, settings, disk, measuring and limiting resources of processes |
| `workflow.go`, `speculate.go`, `mesh.go`, `outputs.go`, `tes.go` | Containers, dependencies, schedules, labels, notifications, repeating slow parts, exchange between parts, output files, GA4GH TES |
| `postgres.go`, `catalog.go`, `folderindex.go` | PostgreSQL, importing the state, the storage catalogue and the index of folders |
| `storeapi.go`, `storefs.go`, `storeaccess.go`, `storemaint.go`, `storecli.go` | HTTP API of the storage, folders and versions, sharing and links, maintenance, `cluster storage` commands |
| `storecrypt.go`, `storeseal.go`, `storecode.go`, `storeid.go`, `storelost.go`, `diskcrypt.go` | Encryption of parts, code and builds in the storage, numbers of data folders, unavailable files, disk encryption check |
| `storage.go`, `repair.go`, `inventory.go`, `hwid.go`, `groups.go` | Storing, restoring copies, comparing with devices, identifying computers, actions with a group of agents |
| `gatewaycerts.go` | Shared certificates of gateways, DNS records for project domains |
| `gatewaydevice.go` | A gateway on a cluster device: issuing the key, checking DNS and access, running on the agent, certificates |
| `durable.go`, `statemirror.go` | Writing to PostgreSQL without stopping the queue, a copy of the files for a standby Main |
| `isolate_*.go` | Isolation of programs on Linux |
| `sealkeys.go`, `backup.go`, `crash.go` | Data key and master key, daily backups, crashes of Main |
| `updatetrial.go`, `updatesign.go`, `updatewave.go`, `cgroup_*.go` | Trial and return of an agent, signature, order of updates, limits of programs on Linux |
| `control.go`, `peernet.go`, `meshlocal.go`, `web/network.js` | State of controllers and gateways, automatic exchange and port checks, Mesh without setup, the Network section |
| `peerplan.go`, `peer.go` | Choosing a route on Main, direct exchange of encrypted parts and relaying |
| `hosting.go`, `hostagent.go`, `projects.go`, `container.go`, `github.go`, `build.go`, `buildlog.go` | Hosting, projects, builds, logs |
| `spec.go`, `params.go`, `launch.go`, `work.go`, `sources.go`, `templates.go`, `templates/` | YAML and JSON descriptions, parameters, launch, `POST /work`, source code for the editor, templates |
| `plugins.go`, `pluginspec.go`, `pluginrun.go`, `pluginui.go`, `plugingit.go`, `plugincli.go`, `plugindev.go`, `packages*.go`, `privileged_*.go`, `semver.go`, `web/plugins.js`, `web/pluginsdk.js`, `sdk/ui/` | Plugins: life cycle and permissions, package check, running and programs on devices, pages and their calls, GitHub, command line, UI SDK |
| `chain.go`, `chainprogress.go`, `stages.go`, `expr.go`, `rules.go`, `schedule.go`, `secrets.go` | Chains and their progress; HTTP requests, approvals, nested chains and runs of a single stage; expressions, event rules, schedules, secrets |
| `plan.go`, `device.go`, `tools.go`, `senses_*.go` | Placement plan, owner's rules and speed, programs and sensors of a device |
| `parts.go`, `stream.go`, `media.go`, `bench/` | Manifest of parts, results and repeating single parts; reading files by ranges; checking video encoders; speed measurement |
| `variants.go`, `codelang.go`, `wasmrun.go`, `engines/` | Actions by system and several source files, npm libraries and building Go, running scripts in WebAssembly and the runtimes for it |
| `runner.go`, `runs.go`, `logexport.go`, `history.go` | Progress of a run on the agent, logs and checkpoints on Main, log export, history and comparison |
| `sync.go`, `lifecycle.go`, `sites.go`, `mounts*.go` | Synchronisation, life cycle, locations, folders inside tasks |
| `keep.go`, `keeper.go`, `compose.go`, `rollout.go` | Disks and databases, their upkeep on the agent, Docker Compose, gradual release |
| `runcli.go`, `pack.go` | The commands `run`, `check`, `export`, `templates`, `logs`, `redo`, packing a project |
| `accounts.go`, `roles.go` | Users and limits, roles and permissions |
| `observe.go` | Metrics and the activity log |
| `hostedge.go`, `hoststats.go` | Request rules, schedules, hooks, notifications; statistics and the request log |
| `s3target.go`, `s3source.go`, `s3bucket.go`, `s3direct.go`, `s3lines.go` | S3 connections: purpose, listing and reading objects, writing and operations with them, direct transfer of results, line-by-line processing |
| `storelist.go`, `fulltext.go`, `code.go`, `limits.go` | Pages of file lists, long outputs and merging into a file, programs in parts, adjustable limits |
| `webdav.go`, `davlock.go`, `s3.go`, `storeusage.go` | Network drive and locks, S3, what the storage contains |
| `gpucards.go`, `gpu_windows.go`, `gpu_unix.go` | Video cards of all manufacturers: finding, sensors, giving them to programs |
| `gpu.go`, `priority.go`, `attach.go` | Video memory, task priority, files and libraries of programs |
| `jointoken.go` | Shared tokens of devices, names of agents |
| `extension.go`, `extension/` | Browser extension: creating the archive, the agent in JavaScript |
| `watch.go` | Notifications about the state of the cluster |
| `web/app.js`, `web/morph.js`, `web/theme.js`, `web/art.js`, `web/connect.js` | Foundation of the panel, updating blocks without recreating them (called through `put()`), theme and language, icons, the connection page |
| `web/newtask.js`, `web/work.js`, `web/chains.js`, `web/studio.js` | Task form, templates and configuration, the builder and runs of chains, the studio |
| `web/storage.js`, `web/files.js`, `web/lists.js`, `web/keep.js`, `web/hosting.js`, `web/project.js` | Storage, lists, databases and volumes, hosting |
| `web/devices.js`, `web/users.js`, `web/roles.js`, `web/settings.js` | Devices, users and roles, settings |
| `sdk/` | Python SDK |
| `examples/`, `kernels/` | Examples and built-in WebAssembly modules |

### 14.3. Third-party components

The code of Orbita is distributed under the [MIT licence](https://github.com/nnveter/orbita/blob/main/LICENSE). © 2026 nnveter.

The licences of the components used are in the files `LICENSE-Go.txt`, `LICENSE-wazero.txt`, `LICENSE-QuickJS.txt`, `LICENSE-x-sys.txt`, `LICENSE-x-crypto.txt` (also x/net and x/text), `LICENSE-PostgreSQL-client.txt`, `LICENSE-yaml.txt`, `LICENSE-xz.txt`, `LICENSE-go-fuse.txt` and `LICENSE-Manrope.txt`. CPython for WebAssembly is downloaded separately and distributed under the PSF licence, which is included in the downloaded archive.

### 14.4. Translations

The code is written in Russian, and the Russian text itself is the key of a translation. All texts of a language are in one file, `lang/en.json`: the panel, messages of Main and agents, built-in templates, installers, the browser extension and the Android app. No wrapping is required in the code: the Russian text is written and its translation is added.

```sh
ORBITA_LANG_UPDATE=en go test -run TestTranslations .   # add new texts with empty translations, remove unused ones
go test -run TestTranslations .                         # what is still missing
```

A new language is a new file. Run the first command with its code, for example `ORBITA_LANG_UPDATE=de`, write its name in `name` and fill in the translations; `lang/en.json` helps to understand the texts. The language then appears in the panel automatically. `{0}`, `{1}` stand for values and may change places. The forms of a plural are three separate texts, as in Russian: one, few, many; a language with two forms uses the first and the last. The same command also creates `install.LANGUAGE.sh`, the server installer in this language.
