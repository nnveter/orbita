# Orbita plugins

[Русская версия](plugins.ru.md)

A plugin adds tools and pages to a cluster: a wrapper over a program, a library or model, distributed processing, an interface of its own. It is not necessary to change the code of Orbita or rebuild it.

- [For users](#installing-and-updating): installation, access, updates, private repositories
- [For developers](#your-first-plugin-in-ten-minutes): the package, templates, dependencies, UI SDK, publishing
- [Security and limitations](#security)

## How it works

- Each tool is a [template](../native/README.md#49-templates-and-parameters) with the identifier `PLUGIN:TOOL`, for example `dev.orbita.media-demo:frame`. So it is available wherever templates are: in the task catalogue, chain builder, schedules, event rules, CLI, API and Python SDK. Plugins have no queue or scheduler of their own.
- A package is identified by the SHA-256 of its contents. A version never changes: an accepted task, its repeat and a chain already started run the code of the version they began with.
- Plugin code never runs on Main. A package is delivered to devices like any uploaded program and is cached there.
- An installed version does not require GitHub: the package is kept in the cluster storage.

## Installing and updating

**Plugins → Install a plugin.** The source is a GitHub repository (`owner/repo` or a link, also to a folder, release or commit) or a ZIP archive. Without a version the latest release is taken, or the main branch if there are no releases. A branch or tag is turned into an exact commit immediately.

Before installation, the version, author, tools, permissions, required programs, images and packages to be downloaded are displayed and, for an update, the modified files and new permissions. The confirmation applies exactly to the contents displayed.

| Action | What happens |
|---|---|
| Disable | New runs are not allowed in the panel, CLI, API, chains, schedules, rules and repeats; pages are closed. Accepted tasks finish, and devices keep looking for the programs they need. Settings and history remain |
| Update | The new version is checked separately and enabled in one write. In the event of an error, the previous version remains in operation |
| Restore | The last five versions and those required by chains are kept. Restoring disables automatic installation |
| Verify integrity, reinstall | Compares the SHA-256 and restores the same contents: from GitHub at the same commit or from the archive uploaded again |
| Remove | The tools disappear. Tasks, results and files remain. The settings and data of the plugin are deleted if the corresponding option is selected. Version numbers are not used again after that: an exact repeat of an old chain is rejected rather than run with another package |

The check for new versions on GitHub is on and runs each 6 hours. **Automatic installation** is off. If it is enabled, new code starts to operate without a review; versions requiring additional permissions, and packages whose version number does not match the tag, is not more recent than the installed one or denotes a pre-release, still await confirmation. If the previous version is restored, updates are disabled or the plugin is removed during the download, the downloaded package is discarded.

A plugin with the same `id` from another repository does not replace the installed one unless the corresponding option is selected. A repository is recognised by its permanent GitHub number; therefore, a new repository with the old name does not count as an update.

### Who can run it

An administrator or a role with the permission **Manage plugins** (`plugins.manage`) installs plugins. This permission enables the installation of code to be run by others and should therefore be granted with the same care as the permission to approve templates.

Other users obtain access on the plugin card, **Actions → User access**: viewing, all or individual tools, configuration. The right to execute custom code is not required. The usual limits of the user apply, and the user's tasks are assigned only to devices available to users.

### Devices

A tool without a container and WebAssembly runs **only on a device marked as trusted** (**Devices → device → Settings**). If there are no suitable devices, the launch plan provides the reason for each.

Missing programs are listed on the card. If the developer has specified a file for the platform, the **Install** button downloads it to the selected device after the address and SHA-256 are confirmed. An agent that runs with administrator rights rejects such a download. Consent covers one file: if a new version of the plugin offers another, a new confirmation is required.

## Private repositories

**Settings → Integrations → GitHub** or **Plugins → GitHub connections**.

1. Sign in to GitHub in the same browser.
2. **Connect GitHub** → enter an organisation if required → **Continue** → **Create GitHub App**. GitHub creates an application owned by the user with only the permissions Contents: read and Metadata: read.
3. **Select repositories** → install the application on the required repositories.
4. In the plugin installation window select the connection and the repository.

Main receives tokens for one hour and one repository. The panel address must be accessible in the browser; GitHub does not require access to Main, so `http://127.0.0.1` is sufficient.

- **Other methods → Existing GitHub App.** If the wizard is unavailable, create a GitHub App manually and enter its App ID and private key.
- **Other methods → Access token.** The fallback is a fine-grained token with the permission Contents: read. Classic tokens are not accepted. If such a connection is made available to other users, all repositories of the token become accessible to them.
- **Several managers.** A connection is visible only to the administrator until it is made available to others. In a connection through an application, each of them signs in to GitHub and has access only to the repositories available to their account. This requires the application's Client secret; the wizard saves it itself.
- **Disconnecting.** "Delete" erases the keys on Main. The application remains on GitHub, where it can be deleted.

## Your first plugin in ten minutes

This section wraps ImageMagick to shrink an image.

```text
resize/
├── plugin.yaml
├── LICENSE
├── scripts/resize.py
└── templates/resize.yaml
```

`plugin.yaml`:

```yaml
plugin_api: 1
id: com.example.resize
name: Image resizing
version: 1.0.0
author: Your name
license: MIT
permissions: [code.native, files.write.outputs]
tools:
  - id: resize
    name: Shrink an image
    template: templates/resize.yaml
    menu: {files: [png, jpg, webp], param: image}
```

`templates/resize.yaml`:

```yaml
orbita: 1
name: Shrink an image
params:
  - {name: image, title: Image, type: file, required: true}
  - {name: width, title: Width, type: number, default: 1200, min: 16, max: 20000, integer: true}
task:
  program: {file: scripts/resize.py}
  environment:
    files: ["${{ image }}"]
    tools: [imagemagick, "python>=3.9"]
  resources: {cpu: 1, memory_mib: 512, timeout: 300}
```

`scripts/resize.py`:

```python
import os, pathlib, subprocess

source = next(pathlib.Path(os.environ["CLUSTER_FILES"]).iterdir())
target = pathlib.Path(os.environ["CLUSTER_OUTPUT"]) / f"{source.stem}-{os.environ['PARAM_WIDTH']}{source.suffix}"
subprocess.run(["magick", str(source), "-resize", os.environ["PARAM_WIDTH"] + "x", str(target)], check=True)
print(target.name)
```

Verify and install it:

```sh
cluster plugin check resize          # without Main: format, paths, permissions
cluster plugin install resize        # a folder, ZIP or owner/repo
cluster run template:com.example.resize:resize -p image=Photos/a.png -wait
```

A complete example with tools of all types is [`native/examples/plugins/media-demo`](../native/examples/plugins/media-demo): FFmpeg, a Python library with dependencies, split → parts → reduce, WebAssembly and an interactive chart.

## plugin.yaml

Unknown fields, repeats and references to missing files are errors with a line number.

| Field | Meaning |
|---|---|
| `plugin_api` | `1` |
| `id` | A permanent identifier: `com.example.media-tools`. Does not change between versions |
| `name`, `author`, `license` | Required. `description`, `homepage`, `docs` are optional, links only `https://` |
| `version` | [SemVer](https://semver.org/). Pre-releases (`2.0.0-rc.1`) are offered only to those who have turned them on |
| `icon` | SVG, PNG or WebP up to 64 KiB |
| `requires.orbita` | `>=1.11.0`, `^1.11`, `>=1.11 <2`, `^1 \|\| ^2` |
| `permissions` | List of [permissions](#permissions) |
| `tools[]` | `id`, `name`, `template`; also `description`, `category`, `icon` (name of a panel icon), `hidden` (only for pages and chains of the plugin) |
| `ui[]` | `id`, `name`, `entry` (an `.html` file), `placement`: `nav` is a menu item, `plugin-page` a button on the card, `dialog` a window |
| `menu` | For a tool and a page, an action in the menu of a file: `files` (extensions or `"*"`), `folders`, `title`; for a tool `param` is the parameter that receives the file |
| `settings[]` | Common settings: like template parameters, of the types `string`, `number`, `list`, `switch`. A program receives `PLUGIN_NAME`, a page `context.settings`. Until a required setting without a default value is specified, new runs and pages are unavailable, and the card indicates the missing value |
| `dependencies[]` | [Programs on a device](#programs-on-a-device) |

### Package limits

An archive of up to 64 MiB, up to 256 MiB unpacked, up to 5000 files, folders nested up to 16 deep. Symbolic links, paths outside the package, names not allowed in Windows and names that differ only in letter case are not allowed.

## Tools

A tool template is an ordinary [description of a task or chain](../native/README.md#411-descriptions-in-yaml-and-json). The differences:

- **The program is taken from the package.** `program.file` names a file: `.py`, `.js` and `.sh` run automatically, for the rest add `command`. `file: .` with `command` runs a command in the root of the package. The working folder is the root of the package.
- **WebAssembly.** `file: tool.wasm` runs without access to the device and requires no trust.
- **Container.** `image` is pinned by its contents: `python:3.13-slim@sha256:…`. The package is visible inside as `/plugin` (also `CLUSTER_PLUGIN`), read only. Writing is possible to `CLUSTER_OUTPUT` and `/tmp`.
- **Not allowed**: `git`, `job`, `module`, `open`, `schedule`, names of other people's secrets and default values for files.
- **Python packages** require an exact version: `packages: [openpyxl==3.1.5]`.
- **Stages** of a chain refer to tools of their plugin by `id`: `template: measure`.

Input, result, progress, checkpoints and parts are [as for any program](../native/README.md#42-running-programs): `CLUSTER_FILES`, `CLUSTER_STREAMS`, `CLUSTER_OUTPUT`, `CLUSTER_PROGRESS`, `PARAM_*`, stdin.

**Files.** A tool receives only what the user has selected and the results of its chain. If a program prints a path to another file and the next stage tries to open it, the run fails.

**Distributed processing.** Memory and video memory of different computers do not add up: a program that cannot split its work runs on one device. To distribute the work, the splitting must be described explicitly: [split, parts, reduce](../native/README.md#413-splitting-work-with-a-program).

### Programs on a device

A requirement is specified in the template: `environment.tools: ["exiftool>=12"]`. Orbita detects Python, Node.js, FFmpeg with its codecs, Blender, Docker, Git, Go, Java, ImageMagick and several other programs automatically. Describe the others:

```yaml
dependencies:
  - tool: exiftool
    title: ExifTool
    homepage: https://exiftool.org
    license: Artistic-1.0-Perl
    platforms: [windows, linux]
    check:
      command: exiftool            # a name without a path
      arg: -version                # --version, -version, -v, -V, version, --help, -h
      pattern: '^(\d+\.\d+)'       # the group is the version
      paths: ["%ProgramFiles%/ExifTool/exiftool.exe"]
    install:
      windows-amd64:
        url: https://example.com/exiftool-13.zip
        sha256: 64 hexadecimal digits
        exe: exiftool.exe          # inside .zip, .tar.gz or .tar.xz
```

The check runs a program that is already installed with one harmless argument and cannot run plugin code. Since Orbita 1.12:

- **`check.codes`** are the codes with which the program answers the question about its version: `codes: [0, 1]`. Without the field, only 0 is accepted. With other codes `pattern` is required.
- **`check.arg: ""`** runs it without arguments. Only a file from `install`, installed with the administrator's consent, is checked this way; copies in `PATH` and `paths` are not run without an argument. Without the field `arg` it is `--version`.
- **AppImage** is one file without unpacking: `url: https://…/tool.AppImage`, and `exe: mkvmerge` is the name under which it is saved. FUSE is not required: Orbita passes `APPIMAGE_EXTRACT_AND_RUN=1`, and the file unpacks itself at each run.
- **`optional: true`** with `purpose` means that not all tools require the program. The card shows what is unavailable without it.
- **`packages`** is the package name for the managers `winget`, `brew`, `apt`, `dnf`, `pacman`, `zypper`, `apk`: `packages: {apt: mkvtoolnix, winget: MoritzBunkus.MKVToolNix}`. The administrator installs it on all devices with one button. Orbita knows the packages of FFmpeg, Git, ImageMagick, Pandoc and Tesseract itself, it is not necessary to describe them. The system repository decides the version, and the package remains after the plugin is removed. On Linux the agent requires root or `sudo` without a password; winget is not available to an agent that runs as a service.
- **`hint`** describes the manual installation of the program for each system. It is displayed to the administrator for devices without the program.
- **`variants`** are other builds for the same platform. A variant is offered to a device matching `gpu` (`nvidia`, `amd`, `intel`) and `tools` (programs detected by Orbita, for example `cuda>=12`). The administrator selects a build and agrees to a particular file.
- **Links in archives** are kept if they do not lead outside the archive. On Windows without the right to create links, copies of the files are made instead.

A program found is added to `PATH`, and its path is passed in `TOOL_EXIFTOOL`. Only files that may be distributed should be specified in `install`, together with their licence.

```yaml
  - tool: whisper-cli
    title: whisper.cpp
    license: MIT
    optional: true
    purpose: speech recognition
    hint: {darwin: brew install whisper-cpp}
    check: {command: whisper-cli, pattern: 'version: (\d+\.\d+\.\d+)'}
    install:
      windows-amd64:
        url: https://example.com/whisper-x64.zip
        sha256: 64 hexadecimal digits
        exe: Release/whisper-cli.exe
        variants:
          - title: CUDA
            gpu: nvidia
            tools: ["cuda>=12"]
            url: https://example.com/whisper-cuda.zip
            sha256: 64 hexadecimal digits
            exe: Release/whisper-cli.exe
```

**A conditional program.** A requirement can depend on parameters and preceding stages; a separate stage for each engine is therefore unnecessary:

```yaml
environment:
  tools:
    - "python>=3.9"
    - "whisper-cli>=1.9 when params.engine == 'whisper'"
    - "eac3to when stages.probe.json.codec == 'dts'"
```

The condition after the word `when` is written as for stages. If it is false, the requirement does not apply.

**Large numbers of parameters.** Parameters are usually passed in the variables `PARAM_*`, not more than 64 together with the others. With `environment: {params_file: true}` all parameters except secrets are in a JSON file whose path is in `CLUSTER_PARAMS`:

```python
params = json.load(open(os.environ["CLUSTER_PARAMS"], encoding="utf-8"))
```

The environment variables of the agent are not visible to a plugin program: it receives only the system variables, `CLUSTER_*`, `PARAM_*`, `PLUGIN_*`, `TOOL_*` and those specified in the template. For values common to all runs use `settings`.

A tool for one system only is restricted with `resources.os: windows` in the template (`windows`, `linux`, `darwin`). The plugin card shows the restriction.

### Progress and folders

- **Share of a stage.** `weight: 8` of a chain stage is its share of the total progress relative to the others, 1 without the field. Skipped stages and those whose condition will surely not hold are not counted.
- **A group of parts.** A page receives `step` (the most frequent step of the parts), `message` (of the first part), `metrics` (a sum of numbers, which adds up speed) and `live`, up to 50 running parts one by one.
- **Moving a folder.** `files: {do: move, from: ["folder:…"], to: …, tree: true}` keeps subfolders, and `copy` works the same way. Without `tree`, all files are placed directly in `to`.

## Permissions

Only necessary permissions should be requested: the list is displayed to the user before installation, and its extension requires new consent.

| Permission | What it opens |
|---|---|
| `tasks.submit`, `tasks.read`, `tasks.cancel` | A page runs the plugin's tools, reads and cancels its runs |
| `files.read.selected` | A page reads selected files |
| `files.write.outputs` | Tools save result files, a page saves files |
| `files.manage` | Chain stages copy, move and delete selected files |
| `files.mount` | Chosen folders are attached inside a run |
| `settings.store` | A page keeps values of the user |
| `code.native` | Programs without a container and WebAssembly |
| `environment.install` | Python packages and `setup` commands |
| `gpu` | Video card |
| `network` | Network for containers, notifications to outside addresses |
| `secrets.selected` | Parameters of the type `secret` |

## Pages and the UI SDK

A page is built HTML, CSS and JavaScript of any framework. It operates in an isolated frame and communicates with Orbita only through `window.orbita`, which Main adds to each page. The types are in [`orbita-ui.d.ts`](../native/sdk/ui/orbita-ui.d.ts).

```js
const { files } = await orbita.ready;            // a file if the page was opened from its menu
const [video] = files.length ? files : await orbita.files.pick({ types: ['mp4', 'mkv'] });
const run = await orbita.tools.run('bitrate', { source: video.id, step: 1 });
const done = await orbita.runs.wait(run.id, (r) => (bar.value = r.progress ?? 0));
const data = JSON.parse(await orbita.files.text(done.files[0].id));
```

| Group | Calls |
|---|---|
| `files` | `pick` (up to 100 files with `multiple: true`), `upload` (from the computer), `granted`, `forget`, `info`, `list`, `read`, `text`, `url` (for `<img>`, `<video>`, with ranges), `save`, `download` |
| `tools` | `run`, `runMany` (up to 100 runs with one confirmation), `requirements` (which programs are required and how many devices have them) |
| `runs` | `get`, `list`, `log`, `watch`, `wait`, `cancel` |
| `store` | `get`, `set`, `remove`, `keys` |
| `ui` | `toast`, `confirm`, `openTool` (the ordinary form), `openDialog`, `closeDialog`, `openRequirements` (programs and their installation), `autoHeight`, `resize`, `scrollTo` |

A failed call throws `OrbitaError` with the fields `code` and `fields`.

`files.upload`, `files.pick` with `multiple`, `files.granted`, `files.forget`, `tools.runMany`, `tools.requirements`, the continuation of `runs.list`, `ui.openRequirements`, `ui.autoHeight` and `ui.scrollTo` appeared in Orbita 1.12: set `requires.orbita: ">=1.12.0"`.

```js
orbita.ui.autoHeight();                          // the frame follows the height of the contents
const lacking = (await orbita.tools.requirements()).filter((x) => !x.found);
if (lacking.length) await orbita.ui.openRequirements(lacking[0].tool);
const files = await orbita.files.upload({ types: ['mkv', 'mp4'], multiple: true });

const started = await orbita.tools.runMany(files.map((f) => ({ tool: 'encode', params: { source: f.id }, name: f.name })));
const refused = started.filter((x) => x.error);  // the others are already queued

const page = await orbita.runs.list({ limit: 100 });
const older = await orbita.runs.list({ limit: 100, before: page.at(-1) });
```

**Access to files.** A selected file is available until the page is closed. In the file window, the user can select "Retain access after the page is closed": the file or folder then remains available, and `files.granted()` returns the list. Access can be taken back on the plugin card or with `files.forget(ids)`. Removing the plugin or changing its source takes back everything. If a file is overwritten, it must be selected again: access is granted to a version. A folder does not depend on this.

**Language.** `look.locale` is the language of the panel with the user's region, for example `ru-RU` or `en-US`. The names and texts of a plugin are shown as its author wrote them.

**What to consider when building**

- Load scripts and styles as files with relative paths. Inline `<script>`, `eval`, loading from a CDN, `fetch` and WebSocket are forbidden by the policy of the page. In Vite set `base: './'`.
- Submitting a `<form>` is forbidden: handle a button click (`type="button"`), not the `submit` event.
- With `ui.autoHeight()` do not set heights in `vh`: the frame adjusts to the page, not the other way round.
- `localStorage`, cookies and IndexedDB are unavailable: use `orbita.store`.
- Theme colours are provided in the variables `--orbita-text`, `--orbita-surface`, `--orbita-accent` and others; `data-theme` on `<html>` is `light` or `dark`. `orbita.on('look', …)` reports a change of theme.
- Only web files are served from the package: HTML, CSS, JS, JSON, images, fonts, media, WASM. Scripts and templates of tools are not available to a page.
- A page cannot pass a secret: open the form of the tool with `ui.openTool`.
- After an update, disabling or a change of permissions open pages are closed with an offer to open them again.

Limits: 20 calls a second, 30 runs a minute (`runMany` separately, up to 100 per call), a message of up to 512 KiB, reading up to 1 MiB per call, saving up to 16 MiB.

## Development and debugging

```sh
cluster plugin dev resize -files samples     # pages in a browser, Main is not needed
cluster plugin dev resize -install           # and installs every change on Main
```

The command checks the package at each save and opens the page again. Errors in `plugin.yaml` and templates are shown above it. The SDK, the security policy and the permissions are the same as in Orbita, and Main is replaced with a stub:

- **Files** are taken from the `-files` folder. What the page uploads and saves is in a temporary folder until the command stops.
- **Runs are simulated:** programs are not run. The result is described by `runs.json` in the `-files` folder; without it a run succeeds in 2 seconds with no files.

```json
{
  "bitrate": { "seconds": 5, "files": ["bitrate.json"] },
  "encode": { "seconds": 1, "error": "No space left on the disk" }
}
```

With `-install` real tools are tested on Main (`-server`, `CLUSTER_ADMIN_TOKEN`). Consent is requested once and again for new permissions. Each such version replaces the previous one from development if that has no unfinished tasks; ordinary versions remain. Use a separate Main: code from the folder runs on its devices immediately. A ready stand with Main, a database and two agents in containers is [`native/examples/dev-stand`](../native/examples/dev-stand).

## Publishing

1. Place the plugin in the root of a repository or in a folder: `https://github.com/you/repo/tree/main/plugins/resize`.
2. Raise `version` and run `cluster plugin check`.
3. Create a release with the tag `v1.1.0`. Users learn about updates from SemVer releases and tags; the text of the release is shown as the description.

The contents should not be modified without a change of the version number. Orbita distinguishes such packages by SHA-256 and warns the user.

## Command line and API

```sh
cluster plugin list | show ID | updates ID | verify ID
cluster plugin preview SOURCE
cluster plugin install SOURCE [-ref v1.2.0] [-path plugins/x] [-connection ID] [-yes]
cluster plugin update ID | rollback ID 1.0.0 | enable ID | disable ID | reinstall ID
cluster plugin settings ID -p NAME=VALUE   # changes the named ones, keeps the rest; NAME= is the default
cluster plugin remove ID [-data]
cluster plugin pack FOLDER [-o FILE.zip]
cluster plugin dev FOLDER [-files DIR] [-port N] [-install]
```

The API is the same `POST /work` with an administrator or user key. Errors are returned in the common format: code 400 with a text, code 422 with a list `Errors`.

| `Action` | Fields |
|---|---|
| `plugins`, `plugin` | `ID` |
| `plugin-refs`, `plugin-preview` | `Plugin.Source`: `Repo`, `Ref`, `RefKind`, `Path`, `Connection`; for an archive `Plugin.Module` is the answer of `POST /work/program` |
| `plugin-install` | `Plugin`: `Token`, `Hash`, `Permissions` from the preview; `OtherSource`. The request can be repeated safely |
| `plugin-enable`, `plugin-disable`, `plugin-uses`, `plugin-check`, `plugin-verify`, `plugin-reinstall` | `ID` |
| `plugin-rollback` | `ID`, `Version` is the number `N` from the list of versions |
| `plugin-settings` | `ID`, `Plugin`: `Settings`, `AutoCheck`, `AutoUpdate`, `Previews`. `Settings` replaces the whole set: fields not named return to their defaults. With `Merge: true` they are kept |
| `plugin-access` | `ID` and `Plugin.Changed`: `{"USER": {"run:frame": true, "view": false}}` changes only the named permissions; or `Plugin.Access`: `{"USER": ["run:frame"], "*": ["run"]}` replaces the whole list |
| `plugin-given`, `plugin-forget` | `ID`; to take back, `Plugin.Files` has file IDs and `folder:PATH`, without the list everything is taken back. Applies only to the user's own files |
| `plugin-tool-install`, `plugin-tool-remove` | `ID`, `Plugin`: `Tool`, `Device`, `Hash` |
| `plugin-remove`, `plugin-purge` | `ID`, `Plugin.Data` |

```python
from orbita import Cluster

cluster = Cluster()
for p in cluster.work("plugins"):
    print(p["ID"], p["Version"])
cluster.run("template:dev.orbita.media-demo:squares", {"numbers": "3 4"}, wait=True)
```

## Security

| What runs | Isolation |
|---|---|
| WebAssembly | No access to the files of the device and the network |
| Container | No rights in the system (`cap-drop ALL`, `no-new-privileges`), the root and the package are read only, the network is off without the permission `network`, the Docker socket is not passed |
| Program | **No isolation.** The code operates with the privileges of the agent and has access to the network and the files of the device. It requires the permission `code.native` and a trusted device |
| Page | A frame without an origin: no access to the panel, the key, cookies, browser storage and the network. Main checks each call twice: by the user's permissions and by those of the plugin |

- Permissions restrict pages, containers, access to the storage and to secrets. They do not stop a native program from using the network or reading the disk of the device; therefore, what matters is trust in the author.
- GitHub keys are encrypted on Main with the administrator key and are sent only to GitHub.
- Installing, updating, access, runs and removal are written to the activity log.

### Limitations

- The versions of the Python packages themselves are pinned, whereas those of their dependencies are not, unless listed explicitly.
- The browser policy does not control WebRTC; therefore, the SDK turns it off in the page before its scripts start.
- A panel opened by an IP address (except 127.0.0.1) cannot confine a page to the plugin's folder: addresses of the same Main are visible to it, but without a key. For plugins of others open the panel by a name.
- GitHub Device Flow is not supported for the command line: a connection is created in the panel, and the CLI uses it with `-connection`.
- GitHub Enterprise Server is not supported.
- Reverting to Orbita 1.10.1 or earlier deletes the records of plugins at the first write, and remaining plugin tasks would run without their restrictions. Before reverting create a backup and finish or cancel these tasks.
