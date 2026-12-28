# Orbita

[![CI](https://github.com/nnveter/orbita/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/nnveter/orbita/actions/workflows/ci.yml)
[**Download v1.13.1**](https://github.com/nnveter/orbita/releases/tag/v1.13.1) · [Quick start](#quick-start) · [Screenshots](#screenshots) · [Guide](native/README.md) · [Security](SECURITY.md) · [Русский](README.ru.md)

Orbita combines computers into a cluster for computing, file storage and hosting. For example, a large CSV can be split by lines, its parts processed on several machines in parallel, and a single report assembled. The cluster is controlled from a browser, the command line or Python.

![In the Orbita panel agents are computing π. The task shows how many of its parts are done and how many are running](docs/screenshots/en/jobs.png)

The control node, **Main**, distributes work, keeps the catalogue of files and routes requests to sites. **Agents** connect to Main themselves; therefore, they can work behind NAT without incoming ports. Both roles and the web panel are contained in a single executable written in Go. The panel, messages and commands are available in English and Russian.

- **[Computing](native/README.md#4-distributed-computing).** Programs in eight languages, containers and WASI modules, [templates](native/README.md#49-templates-and-parameters) and [chains of stages](native/README.md#410-chains-of-stages) with a full-screen studio, descriptions in YAML, [NVIDIA, AMD, Intel and Apple video cards](native/README.md#video-cards). [Several devices can transcode one video file](native/README.md#414-distributed-video-processing).
- **[Storage](native/README.md#5-distributed-storage).** Encrypted copies of files on different computers, folder synchronisation, [S3 buckets as folders](native/README.md#s3-storages).
- **[Hosting](native/README.md#6-hosting-sites-and-apps).** Sites and applications from GitHub, an archive or an image, gradual releases, managed databases.
- **[Plugins](docs/plugins.md).** Tools and pages of other developers from GitHub or ZIP.

Queues of hundreds of thousands of parts, folders with a million files and long logs are processed without loss of performance. Main keeps its state in PostgreSQL.

Devices can [exchange files directly](native/README.md#exchange-between-agents), bypassing Main. Any device with a public address [can be designated as a gateway](native/README.md#27-standby-main-and-gateways) with a single button: sites are served through it and remain available while Main is unavailable. If the active Main fails, a standby Main assumes control. These modes are experimental and disabled by default.

## Quick start

Download [orbita-1.13.1-amd64.zip](https://github.com/nnveter/orbita/releases/download/v1.13.1/orbita-1.13.1-amd64.zip) and its [SHA-256 checksum](https://github.com/nnveter/orbita/releases/download/v1.13.1/orbita-1.13.1-amd64.zip.sha256). A single computer is sufficient to begin. A Git clone and the **Source code** archives have no prebuilt programs or Docker image: they must be [built](#building-from-source).

### Windows x64 with Docker Desktop

1. Start Docker Desktop in the Linux containers mode. In PowerShell run `Get-FileHash .\orbita-1.13.1-amd64.zip -Algorithm SHA256` and compare the hash with the first field of the `.sha256` file.
2. Unpack the ZIP to a separate folder and run `start.cmd`. The script starts PostgreSQL 17, Main and the agent `Docker-PC` with 1 CPU and 512 MiB of memory. At the first start, Docker downloads `postgres:17-alpine` if the image is not yet present.
3. Open <http://127.0.0.1:18080>. Enter the value of `CLUSTER_ADMIN_TOKEN` from the file `main.env` next to `start.cmd`. Save a backup in **Settings → System**.
4. Select **New task → Check the cluster → Quick → Run**. Open the completed check in **Tasks**. The result should be approximately **3.14159**.

To connect the computer itself as a second agent, click **Connect a device**, select Windows and run the command shown in cmd or PowerShell. Use `stop.cmd` to stop the containers. Keep the `*.env` files and the Docker volumes for the next start.

### Linux x86-64 server

From the folder with both downloaded files run the commands one by one. After checking the sum and unpacking, review the installation plan.

```bash
sha256sum -c orbita-1.13.1-amd64.zip.sha256
unzip orbita-1.13.1-amd64.zip -d orbita-1.13.1
cd orbita-1.13.1
sudo bash install.sh --dry-run
```

If the plan is acceptable, run `sudo bash install.sh`. The wizard supports Docker Compose v2 and systemd. For access from other computers, a domain and HTTPS must be configured. The administrator key is kept in `/etc/orbita/main.env`. Connect an agent during the installation or with **Connect a device** in the panel.

[Installation on a server](native/README.md#23-main-on-a-server) · [Connecting devices](native/README.md#24-connecting-devices) · [Updating and migration](native/README.md#26-postgresql-and-moving-from-json)

## Features

The description corresponds to the source code of this branch. The chain studio, HTTP requests and approvals, actions by system and conversion to WebAssembly appeared after release 1.13.1 and will be part of the next one.

| Section | Capabilities |
| --- | --- |
| [Computing](native/README.md#4-distributed-computing) | Run scripts, programs, containers and WASI. Sweep parameters, process files in parts, merge results. Build [chains](native/README.md#410-chains-of-stages) with conditions, HTTP requests and approvals by people, run on a schedule and on events, save templates, describe work in YAML, continue from a checkpoint, compare runs. Divide work with a custom program and transcode one video file on several devices. |
| [Different devices](native/README.md#actions-by-system) | Set an action of its own for Linux, Windows, macOS and Android in one task. [Convert JavaScript and Python to WebAssembly](native/README.md#conversion-to-webassembly) for devices that do not allow programs. |
| [Plugins](docs/plugins.md) | Add third-party tools and pages from GitHub or ZIP and develop plugins without rebuilding Orbita. |
| [Devices](native/README.md#25-device-settings) | Connect with one command, set aside CPU, memory, disk and video memory, manage groups and labels. There are agents for Windows, Linux, macOS, Android, Docker and a Chromium extension. |
| [Storage](native/README.md#5-distributed-storage) | Keep encrypted parts of files on different computers, restore copies, connect external buckets. Synchronise folders, define retention rules and locations. Work with files through the panel, the S3 API and WebDAV. |
| [Hosting](native/README.md#6-hosting-sites-and-apps) | Publish projects from GitHub, an archive or an image, connect domains, check preview versions, release gradually with automatic rollback. Run PostgreSQL, MySQL and Redis with backups, import Docker Compose. |
| [Users](native/README.md#7-users-and-limits) | Invite people, assign roles and quotas, enable two-step sign-in with TOTP and issue tokens for automation. |
| [Integrations](native/README.md#8-programming-interfaces) | Use the CLI, Python SDK, HTTP API, supported GA4GH TES 1.1 operations, Prometheus metrics and CloudEvents notifications. |

## Screenshots

The screenshots show demo clusters with local agents.

<details>
<summary><strong>Devices</strong>: load, resources and capabilities</summary>

![Agents run a computation: busy cores, memory, disk and capabilities of each device](docs/screenshots/en/devices.png)

</details>

<details>
<summary><strong>Network</strong>: control, visitors and exchange between devices</summary>

![A diagram: visitors of sites, Main, the devices and the way each of them sends files](docs/screenshots/en/network.png)

</details>

<details>
<summary><strong>New task</strong>: choosing a scenario and complete examples</summary>

![New task: a quick start with six scenarios, tabs for templates, the builder and the configuration](docs/screenshots/en/task.png)

</details>

<details>
<summary><strong>Chain studio</strong>: tree of stages, code, diagram and progress of a run</summary>

![The studio: a tree of stages with source files, the diagram and code together, the settings of an approval; the run awaits a decision](docs/screenshots/en/studio.png)

</details>

<details>
<summary><strong>Storage</strong>: files and the number of copies</summary>

![A table of files, the number of copies is shown for each](docs/screenshots/en/storage.png)

</details>

<details>
<summary><strong>Hosting</strong>: versions of a running site</summary>

![The versions page of the local site atlas-docs after an archive was uploaded](docs/screenshots/en/hosting.png)

</details>

<details>
<summary><strong>Mobile browser</strong>: progress of a computation</summary>

<img src="docs/screenshots/en/mobile.png" width="320" alt="The mobile web panel with the progress of computing π">

</details>

## Good to know

- **Distribution of work.** Each run must fit on one device. The memory of computers does not add up. Parallel processing requires independent parts, files or sets of parameters.
- **Trust.** Uploaded programs and builds run with the rights of the agent, and scripts in WebAssembly in an isolated environment without a network. Code execution, hosting and access to Docker should be permitted only on suitable nodes. Device installers and QR codes hold an access key.
- **Data.** Main keeps the state, the encryption key, logs and results, and when devices are short, encrypted parts of files temporarily. A backup from the panel contains the key and the catalogue. Back up the data itself on devices and in buckets separately.

[Backups](native/README.md#102-backups) · [Access model](native/README.md#11-security) · [Limitations](native/README.md#12-limitations)

## Building from source

Building Main and an agent for the current operating system requires Go 1.26.12. The web panel is built in at compile time.

```bash
git clone https://github.com/nnveter/orbita.git
cd orbita/native
go test ./...
go build -trimpath -o bin/cluster .
./bin/cluster version
```

On Windows use `-o bin/cluster.exe` to build one program. For the full bundle with the Docker image run `powershell.exe -NoProfile -File .\build.ps1` from `native`, then `.\start.cmd`. The APK also requires the Android SDK and a JDK.

[Structure of the source](native/README.md#142-structure-of-the-source) · [Examples](native/examples/) · [Tests and contributing](CONTRIBUTING.md) · [Translations](native/README.md#144-translations) · [Report a bug](https://github.com/nnveter/orbita/issues/new/choose)

## Licence

Orbita is distributed under the [MIT licence](LICENSE). © 2026 nnveter.

[Licences of third-party components](native/README.md#143-third-party-components) are in the `native` folder.
