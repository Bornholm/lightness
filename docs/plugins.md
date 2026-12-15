# Server plugins

A server plugin is a separate binary that declares tools and answers calls to them. The agent can call these tools. For example, `documents.render_pdf` turns Markdown into a PDF. The server launches each plugin with `hashicorp/go-plugin`, checks the SHA-256 checksum of the binary and the contract version, isolates it, then talks to it over gRPC on a Unix socket.

The first part is for the operator who deploys plugins. The second part is for the developer who writes them.

## For the operator

### Deploy a plugin

You put the binaries on the host and describe each one in a file in the `LIGHTNESS_PLUGINS_DIR` directory. The administration interface cannot install or change a plugin. It only allows tools that are already deployed, per role.

1. Build the binary, static if possible.

   ```sh
   make plugins
   ```

   The binaries land in `dist/plugins`, with their checksums in `dist/plugins/SHA256SUMS`.
2. Copy the binary to the server, into a directory that the account running lightness cannot write to.
3. Write a descriptor in `LIGHTNESS_PLUGINS_DIR`.
4. Restart lightness. Descriptors are read only at startup.
5. Open `/admin/tools`. Each plugin appears there with its state, its version, the start of its checksum, its tools and their declared effects.
6. Allow the tools you want in a role's policy, in the `server_tools_agent` family, by their qualified identifier.

### Descriptor

A descriptor is a `.json`, `.yaml` or `.yml` file. Other files and subdirectories are ignored. An unknown field makes the server refuse the descriptor.

| Field | Required | Effect |
|---|---|---|
| `id` | yes | Plugin name. Lowercase letters, digits, `-` and `_`, 64 characters at most. Unique in the directory. |
| `path` | yes | Path to the binary. A relative path starts from the descriptor directory. |
| `sha256` | yes | SHA-256 checksum of the binary, as 64 hexadecimal digits. |
| `version` | no | Deployed version, shown in the administration interface. |
| `user` | no | System account of the plugin, by name or as `uid:gid`. See [Plugin account](#plugin-account). |
| `limits.cpu_seconds` | no | CPU time over the whole life of the process. Default 3,600. Past it, the kernel kills the process, and the supervisor restarts it on the next call. |
| `limits.memory_bytes` | no | Address space (`RLIMIT_AS`). Default 4 GiB. A Go program reserves more than it uses, so keep at least 1 GiB. |
| `limits.max_processes` | no | Processes and threads (`RLIMIT_NPROC`). Default 256. |
| `limits.max_open_files` | no | File descriptors. Default 256. |
| `limits.concurrency` | no | Concurrent calls to the plugin. Default 4. |
| `destinations` | no | Approved outbound destinations for tools with an external effect. See [Known limitations](#known-limitations). |

```yaml
# /etc/lightness/plugins/wordcount.yaml
id: wordcount
path: /opt/lightness/plugins/wordcount
sha256: 0000000000000000000000000000000000000000000000000000000000000000
version: 1.0.0
limits:
  memory_bytes: 1073741824
  concurrency: 2
```

```json
{
  "id": "render-pdf",
  "path": "/opt/lightness/plugins/render-pdf",
  "sha256": "0000000000000000000000000000000000000000000000000000000000000000",
  "version": "1.0.0"
}
```

Replace the checksum with the one of the deployed binary.

```sh
sha256sum /opt/lightness/plugins/wordcount
```

### Checksum

go-plugin's `SecureConfig` checks the checksum on the open file, and the binary is launched from that same file descriptor. The bytes that were checked are the bytes that run. A binary with a different checksum is never launched. The plugin is then refused with the reason "the checksum of the binary does not match the descriptor".

To update a plugin, replace the binary, update `sha256` and `version`, then restart lightness.

### States

- Ready (`ready`). The plugin runs and its tools can be called.
- Unavailable (`unavailable`). The process crashed or did not start. The supervisor restarts it on a later call. After a failure during a call, it waits at least two seconds. A crash during a call produces an incident identifier, shown in the administration interface and written to the logs. The call is not replayed.
- Refused (`refused`). The plugin is never launched as it is. The causes are a wrong checksum, an incompatible contract version, an invalid declaration, a tool name already taken by another plugin, or isolation that cannot be applied. Its tools do not exist.

A refused plugin does not stop the server from starting. An unreadable `LIGHTNESS_PLUGINS_DIR` directory does.

The supervisor never logs a plugin's output, because it could contain what the plugin received.

### Applied isolation

On Linux, the supervisor does not launch the binary directly. It re-runs its own executable as a launcher, in new namespaces. The launcher applies the controls, then replaces itself with the verified binary. All limits are in place before the plugin's first instruction.

- New network, PID, IPC and UTS namespaces. The network namespace has no interface. Killing the plugin kills everything it started.
- The descriptor's `rlimit` limits, plus `RLIMIT_CORE` set to zero.
- `no_new_privs`.
- Landlock. The plugin can read and execute its binary and the system libraries (`/lib`, `/lib64`, `/usr/lib`, `/usr/lib64`, `/etc/ld.so.cache`), read and write its working directory and a few devices, and nothing else. Depending on the kernel's Landlock version, TCP connections, abstract Unix sockets and signals outside the domain are also denied.
- A seccomp filter that blocks `connect`, datagram Unix sockets and `io_uring`.
- An emptied environment. The plugin receives only the go-plugin handshake variables and `TMPDIR`.
- An ephemeral working directory, created under `TMPDIR` and deleted when the plugin stops.

At startup, the supervisor launches a probe that applies these controls and checks from the inside that they hold. It checks the limits, the absence of a network interface, the failure of an outbound connection, the seccomp filter, the working directory and the environment. If a control is missing, the plugin is refused with the reason "isolation cannot be applied".

### Host requirements

- Linux on amd64 or arm64. The seccomp filter exists only for these two architectures. Outside Linux, no control exists and plugins run only in development mode.
- Landlock active in the kernel, which means listed in `/sys/kernel/security/lsm`.
- If lightness does not run as root, unprivileged user namespaces must be allowed. Some distributions restrict them with a sysctl option or with AppArmor.
- A short `TMPDIR`. The plugin's socket lives in the working directory, and a Unix socket path is limited to 107 bytes. `TMPDIR` must be 56 characters at most. Past that, the plugin is refused.
- A service manager that leaves the process the namespaces and system calls it needs.

```sh
cat /sys/kernel/security/lsm
unshare --user --net --map-current-user true && echo "espaces de noms utilisateur disponibles"
```

### Plugin account

- lightness without root privileges cannot switch accounts. A descriptor with `user` is then refused. Without `user`, the plugin keeps the server's account and groups, inside a user namespace. Isolation relies on namespaces, seccomp and Landlock.
- lightness as root requires a dedicated account. A descriptor without `user` is refused. The account cannot be root.

Running as root with a dedicated account was not tried during V1 development, because the development machine had no root access. Test it on your host before you rely on it.

### Development mode

`LIGHTNESS_PLUGINS_INSECURE_DEV=true` launches a plugin even when the probe fails. The plugin then runs without namespaces, with limits applied on a best-effort basis. It switches account only if the server runs as root. The logs carry a warning, and `/admin/tools` shows a red "Sans isolation" ("No isolation") banner for each affected plugin.

This mode is for development only. Never turn it on in production.

### Budgets

Each tool declares a maximum time per call and a maximum size for its input and for its output. The supervisor refuses a plugin if one of its tools declares more than 10 minutes or more than 64 MiB. A call that exceeds its budget fails, and its late result is discarded.

Arguments are validated against the tool's input schema before they reach the plugin. The answer is validated against the output schema, when the tool declares one.

### Authorization and confirmation

The right to use a tool is checked on each call, against the policy published at that moment. Removing a tool from a policy removes it even from a turn already in progress.

A tool that declares an external effect (`transmit` or `modify_external`) follows two more rules:

- Without an approved destination in the descriptor, it does not run.
- The user must confirm each call. The confirmation or refusal is written to the audit log.

The server records each call before it runs it. An external-effect call that is interrupted (crash, shutdown, timeout), or requested again with no recorded result, gets a result saying that the state of the external action is unknown. It is never run again.

### Known limitations

- A plugin has no network access. A tool with an external effect can therefore transmit nothing in V1, even with an approved destination. The checks on destinations, confirmation and unknown state are in place, but they would need an egress relay to the approved destinations, which is not written yet.
- A dedicated account is possible only as root, and that case was not tried.
- The SDK provides for attachments on a call, but the server sends none for now. A plugin receives only its arguments.
- Adding, removing or updating a plugin requires a restart.

## For the developer

### The SDK

The SDK is the Go module `github.com/bornholm/lightness/sdk/plugin`, in `sdk/plugin`. A plugin imports only this module, never the server's packages. The repository has no tag yet. A plugin outside the repository references it with a `replace` directive, as `plugins/go.mod` does.

```
require github.com/bornholm/lightness/sdk/plugin v0.0.0-00010101000000-000000000000

replace github.com/bornholm/lightness/sdk/plugin => ../lightness/sdk/plugin
```

The contract is named `lightness.plugin.v1`. Its version (`plugin.ContractVersion`, 1) is part of the handshake. A server that speaks another version refuses the plugin before any call.

### A first plugin

`plugins/examples/wordcount` is a complete example, built with the SDK alone.

```go
package main

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/bornholm/lightness/sdk/plugin"
)

func main() {
	plugin.Serve(plugin.Tool{
		Name:        "text.word_count",
		Description: "Counts the words, characters and lines of a text.",
		Input: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"text": map[string]any{"type": "string", "description": "The text to count."},
			},
			"required":             []any{"text"},
			"additionalProperties": false,
		},
		Output: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"words":      map[string]any{"type": "integer"},
				"characters": map[string]any{"type": "integer"},
				"lines":      map[string]any{"type": "integer"},
			},
			"required": []any{"words", "characters", "lines"},
		},
		Handler: func(_ context.Context, call plugin.Call) (plugin.Result, error) {
			var args struct {
				Text string `json:"text"`
			}
			if err := call.Bind(&args); err != nil {
				return plugin.Result{}, err
			}

			lines := 0
			if args.Text != "" {
				lines = strings.Count(strings.TrimSuffix(args.Text, "\n"), "\n") + 1
			}

			return plugin.JSON(map[string]int{
				"words":      len(strings.Fields(args.Text)),
				"characters": utf8.RuneCountInString(args.Text),
				"lines":      lines,
			})
		},
	})
}
```

Build a static binary, then compute its checksum for the descriptor.

```sh
cd plugins
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ../dist/plugins/ ./examples/wordcount
sha256sum ../dist/plugins/wordcount
```

A dynamic binary also works, because Landlock allows reading the system libraries. A static binary does not depend on the host.

Run by hand, outside lightness, the binary prints "This binary is a plugin" and exits with code 1. To try it, deploy it on a development server, or write a test like the ones in `plugins/render-pdf/render_test.go`.

### Declare a tool

`plugin.Serve` takes one or more `plugin.Tool`. An invalid declaration stops the process with a message on standard error.

| Field | Effect |
|---|---|
| `Name` | Qualified identifier, lowercase words joined by dots, at least two (`documents.render_pdf`). The model sees it with `_` in place of the dots. |
| `Description` | What the tool does, written for the model. |
| `Input` | JSON Schema of the arguments. `nil` accepts any object. |
| `Output` | JSON Schema of the result's JSON content. `nil` for a tool that answers in text. |
| `Timeout` | Time budget of a call. Default 30 seconds. |
| `MaxInputBytes` | Maximum size of the arguments. Default 1 MiB. |
| `MaxOutputBytes` | Maximum size of the result and its files. Default 8 MiB. |
| `Effects` | What the tool does beyond computing. |
| `Command` | Optional. Makes the tool a command of the conversation too, see below. |
| `Handler` | The function that answers calls. |

The server caps budgets at 10 minutes and 64 MiB. A tool that declares more gets its whole plugin refused.

A tool name belongs to the first plugin that declares it. A second plugin that declares the same name is refused.

### Declare a command

A tool can also be a command of the conversation, which the user types after `/`. The server calls the tool with what the user typed after the name, in the property `Argument` of the arguments.

```go
plugin.Tool{
	Name:  "text.word_count",
	Input: input, // with a string property "text"
	Command: &plugin.Command{
		Name:        "wordcount",
		Description: "Compte les mots d'un texte.",
		Hint:        "<texte>",
		Argument:    "text",
	},
	Handler: handler,
}
```

| Field | Effect |
|---|---|
| `Name` | What the user types after `/`: lower case letters, digits, `-` and `_`, starting with a letter. `help`, `compact` and `reset` belong to the server. |
| `Description` | What the command does, for the user, 300 characters at most. |
| `Hint` | What to type after the name, 80 characters at most. |
| `Argument` | The property of `Input`, of type string, that receives the text typed. Empty when the tool takes no argument. The schema may require no other property. |
| `Prompt` | `true`: the text the tool returns is sent to the agent as the user's message. `false`: it is shown to the user, and the agent sees nothing. |

The command is offered to the roles whose policy allows its tool in the `server_tools_agent` family. A tool with the `transmit` or `modify_external` effect needs an approved destination, as for the agent. Typing the command is the confirmation, and the audit log records each call as `command.run`. A command runs only when no turn is open. It carries text only: the server names the files the tool returns and drops them. A command of the workspace or of the directory of definitions with the same name comes first. The field is an addition to version 1 of the contract: a plugin built with an earlier SDK still works, without commands. When two plugins declare the same command, the first tool in alphabetical order keeps it. `plugins/examples/wordcount` declares one command of each kind.

### Declared effects

| Effect | Constant | Meaning |
|---|---|---|
| `read` | `plugin.EffectRead` | The tool reads data from outside the call. |
| `transmit` | `plugin.EffectTransmit` | The tool sends data outside the server. |
| `modify_external` | `plugin.EffectModifyExternal` | The tool changes an external system. |

A tool that declares no effect only computes on what it receives. The server knows nothing about the tool beyond what it declares. An undeclared effect is therefore an effect the tool must not have. `transmit` and `modify_external` trigger human confirmation and the requirement for an approved destination. Remember that in V1 a plugin has no network.

### Answer a call

The `Handler` receives a `plugin.Call`. It holds the tool name, the arguments already validated against `Input`, and an opaque correlation identifier that links the call to the server logs. `call.Bind(&v)` decodes the arguments.

The result is a `plugin.Result`:

- `plugin.Text(s)` answers in text.
- `plugin.JSON(v)` answers in JSON. If the tool declares `Output`, the answer must match it.
- `Files` adds output files.

An error returned by the `Handler` is shown to the model as the tool's failure. It must contain nothing the model should not read. The context is cancelled when the user stops the turn or the time budget runs out. A long computation must watch it, as `plugins/render-pdf/main.go` does.

The plugin receives no token, no user identifier, no storage path and not the server's environment. It writes only to its ephemeral working directory, which is also `TMPDIR`.

### Output files

An output file has a name, a media type and content. The name is a plain name, without `/`, `\` or a null character, of 255 bytes at most. The media type must be valid. The server refuses a result that breaks these rules.

```go
result, err := plugin.JSON(map[string]any{"file": name, "pages": pages, "bytes": len(pdf)})
if err != nil {
	return plugin.Result{}, err
}
result.Files = []plugin.File{{Name: name, MediaType: "application/pdf", Content: pdf}}

return result, nil
```

The file does not go straight into the workspace. It goes back to the tab that started the turn, which offers it to the user. If the user saves it, the write goes through the WebAssembly module's guard with the `plugin` actor. An existing file is replaced only if the agent has read its current version. Until the user saves it, the file exists only in the tab. The model receives only a mention of the file, with its name, type and size.

### The reference tool

`plugins/render-pdf` provides `documents.render_pdf`. It takes Markdown (headings, paragraphs, lists, bold, italic, code, simple tables), an optional title and a page size, and returns a PDF. It is written in pure Go, reads no file, opens no connection and declares no effect. Its budget is 30 seconds, about 1 MiB of input and 32 MiB of output.

### Regenerate the contract

The gRPC code in `sdk/plugin/pluginv1` is committed. To regenerate it after a change to `sdk/plugin/proto/lightness/plugin/v1/plugin.proto`, install `protoc`, then run `make proto`.

```sh
make proto
```

This target first installs `protoc-gen-go` and `protoc-gen-go-grpc` into `GOPATH/bin`.
