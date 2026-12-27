# Contributing to Orbita

[Русская версия](CONTRIBUTING.ru.md)

## Reporting a problem

Review the [existing issues](https://github.com/nnveter/orbita/issues). For a new bug specify the version from `cluster version`, the OS, the way of installation and the smallest steps on test data. If the problem concerns access to other people's data, keys or running code, use the [private channel](SECURITY.md). Issues and pull requests are welcome in English and Russian.

## Checking changes

The source is in [native](native/). Main and the agent require Go 1.26.12. The web panel is built into the program, JavaScript requires no separate build.

```sh
cd native
gofmt -l .
go vet ./...
go test -count=1 ./...
go build -trimpath -o bin/cluster .
```

`gofmt -l .` must print an empty list. On Windows build to `bin/cluster.exe`.

| Object of the change | More checks from the `native` folder |
| --- | --- |
| Any text | Add its translation, see [below](#texts-and-translations). |
| The panel | Run `node --check web/app.js` for each changed JS file with its own path. Verify a narrow and a wide browser window. |
| The browser agent | With Node.js installed run `go test -count=1 -v -run '^TestExtensionCompute$' .`. The test supplies the script with the reference output of the native agent to compare. |
| The SDK | Run `python -B -m unittest discover -s sdk`. |
| How the state is stored | Set `ORBITA_TEST_DATABASE_URL` to a separate test database and run `go test -count=1 -run '(?i)postgres' .`. The tests create and delete schemas. |
| The agent and containers | For Docker integration tests, set `ORBITA_DOCKER_TEST=1` in a test environment and repeat the Go tests. |

[Full build](native/README.md#141-building-and-tests) · [Map of the source](native/README.md#142-structure-of-the-source) · [CI checks](.github/workflows/ci.yml)

## Texts and translations

The texts in the code are Russian, and each is the key of its translation in `native/lang/en.json`. No wrapping is required. After changing a text run:

```sh
ORBITA_LANG_UPDATE=en go test -run TestTranslations .
```

New texts appear in `lang/en.json` with an empty translation, and unused ones are removed. Fill in the empty ones and run the command again: it also creates `install.en.sh` anew. CI does not accept missing translations. A new language is added with the same command, see [Translations](native/README.md#144-translations).

The documents exist in pairs: `README.md` is in English, `README.ru.md` in Russian. Change both.

## Preparing a pull request

Describe the problem, what has changed and how to check it. For a bug fix add a test that reproduces it. Note changes of the data format, settings and the way to update. If the interface changes, attach a screenshot with demo data.

Before submission, review `git diff --cached` and `git status --short`. Leave out local state, generated installers, passwords and [other sensitive data](SECURITY.md).

Changes are accepted into `main` only through a pull request with a successful **CI passed** check. If only documents change, tests and builds are skipped. A new commit in a pull request cancels the previous run.
