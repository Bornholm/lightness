# Development

## Build requirements

- Go 1.27.4 or later (the `go` directive of `go.mod`).
- Node.js and npm, for the workspace application, the extension SDK and the browser tests.
- TinyGo 0.43.0, which builds `hardness-tools.wasm` as hardness does. The CI installs it with `.github/actions/setup-tinygo`, and `make TINYGO=/path/to/tinygo` names another one.
- `zip`, to package the extensions (`make extensions`), and `sha256sum`, for the plugins (`make plugins`).
- Network access on the first build. `make generate` installs `templ` in `tools/templ/bin`, and `make web` runs `npm ci`.
- `protoc`, only to regenerate the code of the plugin contract (`make proto`). That code is committed in `sdk/plugin/pluginv1`.

`make build` produces `bin/lightness`. The binary embeds the workspace application, the WebAssembly module and the built-in extensions.

## Development server

`internal/devserver/dev_test.go` starts a complete instance on fakes. An identity provider signs you in without asking anything, a fake model answers from a script and a temporary local storage keeps the files. A WebDAV server over HTTPS on the loopback address serves personal storage locations. The server prints its URL and account, and the guard admits its address.

```sh
make wasm web extensions plugins
TMPDIR=/tmp LIGHTNESS_DEV=1 go test ./internal/devserver -run TestServe -timeout 0 -v
```

The server prints its address when it starts. Three variables configure it.

- `LIGHTNESS_DEV_USER` chooses who is signed in. An address in `@exemple.fr` is an analyst, `root@exemple.fr` is an administrator. The default is `alice@exemple.fr`.
- `LIGHTNESS_DEV_URL_FILE` names a file where the server writes its address.
- `LIGHTNESS_DEV_TEST_EXTENSIONS=1` also installs the extensions of `dist/test-extensions`, which the browser tests use.

The server installs and approves the extensions of `dist/extensions` and allows them to analysts. It starts the `render-pdf` plugin of `dist/plugins` if you built it, isolated when the host allows it, without isolation otherwise.

The fake model reacts to keywords in the message. The interface and these keywords are in French: `écris a.txt: contenu` (write a file), `lis a.txt` (read it), `liste` (list the directory), `shell: command`, `qcm`, `formulaire`, `diagramme`, `pdf`, `souvenir` (calls `memory_recall`), `contexte` (shows what the extensions added to the instructions).

## Tests

```sh
make test       # Go tests of the server, the plugin SDK and the plugins
make test-web   # tests of the workspace application (Vitest) and of the memory ranking
make test-e2e   # browser tests (Playwright) against the development server
```

The plugin tests create Unix sockets under `TMPDIR`. A socket path is limited to 107 bytes, so a long `TMPDIR` makes these tests fail. Keep `TMPDIR` short, for example `/tmp`.

`make test-e2e` builds the WebAssembly module, the application, the extensions and the plugins, starts the development server, then drives Chromium. If the Chromium of Playwright is not installed, point `PLAYWRIGHT_CHROMIUM_PATH` at the one of your system.

```sh
TMPDIR=/tmp PLAYWRIGHT_CHROMIUM_PATH=/usr/bin/chromium make test-e2e
```

To target a server you started yourself, give its address in `E2E_BASE_URL`.

## Releases

`.github/workflows/ci.yml` runs the Go, web and browser tests on every push and pull request, then builds the release artifacts as a snapshot without publishing them. A `v*` tag publishes, through GoReleaser, static binaries for Linux and macOS (amd64 and arm64) and the Linux image `ghcr.io/bornholm/lightness`.

To build the same artifacts on your machine, run `goreleaser release --snapshot --clean`. They land in `release/`.

The image holds no server plugin. A local storage location must point inside `/data` or another mounted volume.

`PLAN.md`, in French, holds the implementation plan and the decisions taken along the way.
