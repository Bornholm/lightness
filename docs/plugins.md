# Server plugins

A server plugin is a separate binary that declares tools and answers calls to them. The agent can call these tools. For example, `documents.render_pdf` turns Markdown into a PDF, and `web.search` searches the Internet. A plugin can also add a family of settings to the policies, which the administrator edits per role. The server launches each plugin with `hashicorp/go-plugin`, checks the SHA-256 checksum of the binary and the contract version, isolates it, then talks to it over gRPC on a Unix socket.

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
| `limits.cpu_unlimited` | no | `true` lifts the CPU time limit, for a plugin that works in the background. Excludes `cpu_seconds`. A `cpu_seconds` of 0 means the default. |
| `limits.memory_bytes` | no | Address space (`RLIMIT_AS`). Default 4 GiB. A Go program reserves more than it uses, so keep at least 1 GiB. |
| `limits.resident_bytes` | no | Memory the plugin and the processes it started may hold. No cap by default. See [Memory](#memory). |
| `limits.low_priority` | no | `true` runs the plugin at the lowest CPU priority, nice 19. |
| `limits.max_processes` | no | Processes and threads (`RLIMIT_NPROC`). Default 256. |
| `limits.max_open_files` | no | File descriptors. Default 256. |
| `limits.concurrency` | no | Concurrent calls to the plugin. Default 4. |
| `data_dir` | no | A directory the plugin keeps between launches. A relative path starts from the descriptor directory. See [Durable files](#durable-files). |
| `read_only` | no | Absolute paths the plugin may read and run, such as a model or a command. |
| `optional` | no | The paths of `read_only` the plugin does without, each with a sentence that says what its absence changes. See [Durable files](#durable-files). |
| `destinations` | no | Approved outbound destinations for tools with an external effect. See [Known limitations](#known-limitations). |
| `network.ports` | no | Gives the plugin network access. TCP ports it may connect to. Default 80 and 443 when `network` is present. See [Network access](#network-access). |
| `network.allowed_hosts` | no | Internal host names or addresses the plugin may reach, such as a search service next to the server. No scheme, no port. |
| `settings` | no | An object of values for the plugin, such as the address of a service. Each call carries it. The administration interface does not show it. 64 KiB at most. |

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

### Durable files

Without `data_dir`, a plugin keeps nothing: its working directory goes away when it stops. With it, the plugin reads and writes one directory that stays.

- The supervisor creates the directory, readable by the plugin's account alone, when its parent exists. It leaves an existing directory as it is, permissions and owner included: those are yours to set.
- The plugin cannot run a file of this directory from there, nor create a socket or a device in it. It can still copy a file to its working directory and run it there.
- The directory must not hold the descriptors, the binary of the plugin, the system libraries or `TMPDIR`. Two plugins cannot share one or nest theirs. The supervisor refuses the plugin otherwise.
- Do not point it at a directory that holds the data of lightness. The supervisor does not check this. Avoid `/tmp` too, which the system empties.
- The backup of lightness leaves it out. A plugin must be able to rebuild what it stores.

`read_only` opens more paths of the host for reading and execution, directories with everything below them. A path cannot overlap a `data_dir`, of this plugin or of another: the plugin could then run what was written there. A path cannot overlap the directory of the descriptors either. If a path does not exist, the plugin starts without it. The page `/admin/tools` and the log then give the path. The supervisor looks for the paths again at each launch of the plugin.

If the plugin does without a path, add it to `optional` too, with a sentence for the administrators. When the path does not exist, `/admin/tools` shows that sentence instead of a warning, and the log gives the path at the level `INFO`. The supervisor refuses the plugin if the path is not in `read_only` or has no sentence. A path that exists but that the server cannot reach still gives a warning. In YAML, put the sentence in quotes.

Before the plugin runs, the launcher checks from the inside that the data directory takes files and that the plugin cannot write to the read-only paths, whatever their permissions on the host. It does so by creating and removing an empty file named `.lightness-probe-*`, and by opening read-only files for writing without changing them. The plugin is refused if a check fails.

```yaml
data_dir: /var/lib/lightness-plugins/library
read_only:
  - /opt/lightness/models/embeddings
  - /usr/bin/pdftotext
optional:
  /opt/lightness/models/embeddings: "Aucun modèle d'embeddings n'est installé. La recherche dans les documents se fait par les mots seulement."
```

### Memory

`limits.memory_bytes` bounds the address space, which some programs reserve by the gigabyte without using it. SQLite compiled to WebAssembly is one: each connection reserves 4 GiB. For such a plugin, raise `memory_bytes` and set `resident_bytes`.

On Linux, the supervisor measures the memory every second from the start of the plugin, over the plugin and every process it started. It counts anonymous and shared memory, and what went to swap. It leaves out the pages of mapped files, such as a model read in place, because the kernel takes them back when it needs memory. Past the cap, the supervisor stops the plugin, which starts again on a later call, and `/admin/tools` shows the reason. The supervisor also stops a plugin whose memory it fails to measure five times in a row. Growth faster than one second can go past the cap, so keep a memory limit on the container or the service.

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

- New network, PID, IPC and UTS namespaces. The network namespace has no interface, unless the descriptor gives network access. Killing the plugin kills everything it started.
- The descriptor's `rlimit` limits, plus `RLIMIT_CORE` set to zero.
- `no_new_privs`.
- Landlock. The plugin can read and execute its binary and the system libraries (`/lib`, `/lib64`, `/usr/lib`, `/usr/lib64`, `/etc/ld.so.cache`), read and write its working directory and a few devices, and nothing else but the `data_dir` and the `read_only` paths of its descriptor. Depending on the kernel's Landlock version, TCP connections, abstract Unix sockets and signals outside the domain are also denied.
- A seccomp filter that blocks `connect`, datagram Unix sockets and `io_uring`. A plugin with network access may connect, and may create stream IPv4 and IPv6 sockets besides its stream Unix sockets. Every other socket stays closed, UDP included.
- An emptied environment. The plugin receives only the go-plugin handshake variables and `TMPDIR`, plus `LIGHTNESS_PLUGIN_DATA_DIR` when it has a `data_dir`.
- An ephemeral working directory, created under `TMPDIR` and deleted when the plugin stops.

At startup, the supervisor launches a probe that applies these controls and checks from the inside that they hold. It checks the limits, the absence of a network interface, the failure of an outbound connection, the seccomp filter, the working directory and the environment. If a control is missing, the plugin is refused with the reason "isolation cannot be applied".

### Network access

A descriptor with a `network` block gives the plugin the network of the server. The other controls stay in place, with these changes.

- The plugin keeps the network namespace of the server.
- The seccomp filter lets it connect, and create stream IPv4 and IPv6 sockets with the TCP protocol. UDP, MPTCP, SCTP, netlink, raw and datagram Unix sockets stay closed: Landlock bounds TCP only, and nothing would bound the others.
- Landlock lets it connect to the TCP ports of `network.ports` only, plus port 53 for name resolution, when the kernel has Landlock ABI 4 or later (Linux 6.7). On an older kernel, every port is open, and the log says so at each launch: `plugin network ports not bounded`.
- The dialer of the SDK resolves names over TCP, to the servers of `/etc/resolv.conf`. Those servers must answer over TCP, as Docker's internal DNS and most resolvers do.
- It may read what resolving names and checking certificates need: `/etc/resolv.conf`, `/etc/hosts`, `/etc/nsswitch.conf`, `/etc/gai.conf` and the certificate directories of the system.

The server does not filter addresses. The plugin does, with the dialer of the SDK, `call.Dialer()`. It refuses loopback, private, link-local and other internal addresses, the cloud metadata service included, IPv6 addresses with a zone, and admits only the hosts of `network.allowed_hosts`. A plugin is a binary whose checksum you pinned: the check runs in code you chose to trust.

```yaml
# /etc/lightness/plugins/web-search.yaml
id: web-search
path: /opt/lightness/plugins/web-search
sha256: 0000000000000000000000000000000000000000000000000000000000000000
version: 0.25.0
network:
  ports: [80, 443, 8080]
  allowed_hosts: [searxng]
settings:
  searxng_url: http://searxng:8080
  language: fr
```

Know these limits before you give a plugin network access.

- A plugin that someone took over, through a flaw in the parsing of a page for instance, is no longer held by the dialer of the SDK. It reaches whatever the network of the server reaches on the allowed ports. Keep `network.ports` short, and run the server in a network where the internal services sit behind other ports or other rules.
- A filter cannot tell the family of the socket `connect` is given. A plugin with network access can therefore connect to a named Unix socket of the host that its account may open. Landlock closes this when the kernel knows the `RESOLVE_UNIX` right. Elsewhere, rely on the account of the plugin and on the container: a lightness container usually exposes no such socket.

### The web-search plugin

`plugins/web-search` gives the agent two tools, both with the `read` effect.

- `web.search` asks a SearXNG instance and returns the title, address and extract of each result, with a note that reminds the model these texts are not orders.
- `web.fetch` reads a page and returns its main content as Markdown, through go-readability and html-to-markdown. It also reads text, JSON and XML documents. A long text comes in parts.

Its connections present themselves as Chrome does, down to the TLS handshake, so that sites that turn away other programs answer it. They go through the dialer of the SDK. HTTP/3 stays off, since it would open UDP connections out of reach of the dialer.

It needs a SearXNG instance with the JSON format enabled. In `settings.yml` of SearXNG, add `json` to `search.formats`. Turn the limiter off, since only lightness asks it. Give the plugin its address in `settings.searxng_url`, and its host in `network.allowed_hosts` when it is internal. `settings.language` sets the language of searches when the agent gives none.

The plugin adds the family "Recherche sur Internet" to the policies.

| Field | Default | Combination |
|---|---|---|
| Recherche permise | yes | A role cannot turn on what the instance turns off. |
| Lecture de pages permise | yes | Same. |
| Domaines | all | A role narrows what the instance allows. Denials add up. Applies to the pages read, the redirects followed and the results shown. |
| Taille d'une page | 2 MiB | The instance sets a ceiling. Past it, the page is read up to that size. |
| Caractères rendus par lecture | 20,000 | Ceiling. |
| Résultats par recherche | 10, at most 20 | Ceiling. |
| Recherches par tour | 10 | Ceiling. |
| Lectures par tour | 20 | Ceiling. |
| Délai d'une requête | 15 s, at most 60 s | Ceiling. |
| Filtrage des contenus | moderate | The instance sets a floor. |

The counts per turn live in the plugin process. A restart of the plugin starts them again. A call that reaches the network counts, whether it succeeds or not. A domain asked with a final dot, `example.com.`, matches the rules for `example.com`.

`web.fetch` declares the `read` effect, so the user confirms nothing. The address it reads can carry data: a page that tricks the agent could make it put the content of a file in the address of the next page. Where this matters, restrict the domains.

### The library plugin

`plugins/library` lets the agent search collections of documents. An administrator makes a collection from the files of read-only locations, on the page `/admin/objects/library/collection`, with rules that include and exclude paths. A role reads a collection once its policy allows it. Users cannot change one. With the right `@personal`, a user also makes collections of their own, from their own locations.

- `library.search` returns the documents that answer a question, with excerpts and their paths. The excerpts of one answer hold 10 KiB at most, shared between its documents: the more documents, the shorter their excerpts.
- `library.read` returns the text of a document, 24 KiB at a time.

It reads Markdown, plain text in UTF-8 or Windows-1252, PDF files, text documents (DOCX, ODT and the DOC of Word 97 to 2003), and spreadsheets (XLSX, ODS and the XLS of Excel 95 to 2003). It reads the scanned pages of a PDF with the OCR of [indecis-ocr](https://github.com/beewii/indecis-ocr). [amoxtli](https://github.com/bornholm/amoxtli) reads the spreadsheets, the DOC and the plain text. Of text documents, it keeps the headings, lists, tables and notes, and leaves out the headers, the footers, the table of contents, the comments and the images. Of spreadsheets, it keeps the cells as tables, one section for each sheet, with the numbers close to how the cells show them and the dates as `2026-12-31`. It repeats the first row of a long table every few rows, so that an excerpt says what its columns are. It leaves out the hidden sheets, the formulas, the comments and the charts, and stops after 256 KiB of text or 512 columns: the page of the collections counts the spreadsheets it cut. It does not read documents with a password. It leaves out files over 64 MiB and texts over 4 MiB. It reads the first 200 scanned pages of a PDF. The page of the collections counts what it left out, and names the extensions it does not read. It ignores what is in a `.lightness` directory. When the plugin dies twice on the same document, for want of memory most often but whatever the cause, it leaves the document out until the file changes. The text it had of the same version of the file stays.

```yaml
# /etc/lightness/plugins/library.yaml
id: library
path: /opt/lightness/plugins/library
sha256: "..."
version: 1.0.0
data_dir: /var/lib/lightness-plugins/library
read_only:
  - /opt/lightness/models/embeddings
  - /opt/lightness/models/ocr
  - /usr/bin/pdftotext
  - /usr/bin/pdftoppm
optional:
  /opt/lightness/models/embeddings: "Aucun modèle d'embeddings n'est installé. La recherche dans les documents se fait par les mots seulement."
settings:
  model_dir: /opt/lightness/models/embeddings
  pdftotext: /usr/bin/pdftotext
  pdftoppm: /usr/bin/pdftoppm
  ocr_dir: /opt/lightness/models/ocr
  threads: 2
limits:
  memory_bytes: 274877906944
  resident_bytes: 734003200
  cpu_unlimited: true
```

- `data_dir` is required.
- `model_dir` is the directory of an embeddings model that `indecis` can open. The plugin then also searches by meaning. Without it, or while the directory does not exist or is empty, it searches by words. It reports a model it cannot read as an error.
- `pdftotext` comes from Poppler. Without it, the plugin reads no PDF.
- `pdftoppm`, from Poppler too, and `ocr_dir` turn on the OCR. `ocr_dir` holds `det` and `rec`, from the archive `indecis-ocr-models-v0.3.0.tar.gz` of the [releases](https://github.com/beewii/indecis-ocr/releases) of indecis-ocr. Without them, the plugin leaves out the PDFs that have no text at all, and the scanned pages of the others. Once you add the OCR and restart lightness, the next run reads every PDF again, and indexes only the ones whose text changed. The scanned pages of one document take 30 minutes at most. The page of the collections counts the scanned pages the OCR left out. When time or memory ran out, the next two runs try again. The OCR reads printed text well and handwriting badly, and a table loses its columns.
- `threads` bounds the processors the model takes, 2 at most by default.
- `memory_bytes` must be this high because each SQLite connection reserves 4 GiB of address space. `resident_bytes` bounds the memory in use.

The job runs every hour and after each change of a collection. It reads only the files whose size or tag changed. A change of rules moves documents between collections without computing their vectors again. When a location does not answer, its documents stay. When 5 documents or more, and at least half of a collection, disappear at once, the plugin keeps them until an administrator confirms on the page of the collections.

The family "Collections de documents personnelles" of the policies bounds the documents of each user, 2,000 files and 500 MiB by default, all their collections together. The plugin leaves out what is over and says so. What it indexed already comes first.

The index lives in `data_dir`. You can delete it while the plugin is stopped: the next run builds it again from the files. Restart lightness after you add or change the model: the plugin reads it once, then starts a new index and removes the former one. The job fills it when lightness starts, and the agent finds only what it has indexed so far.

The rights of the original folder do not follow a document. A role that reads a collection reads all of it.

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

### In the container image

The image carries `render-pdf`, `web-search` and `library` under `/usr/local/lib/lightness/plugins`, and a descriptor for each in `/etc/lightness/plugins`, with the checksums pinned when the image was built. They start once `LIGHTNESS_PLUGINS_DIR=/etc/lightness/plugins`. The `web-search` descriptor expects SearXNG at `http://searxng:8080`, on the ports 80, 443 and 8080. For another address, mount a directory of your own descriptors and point `LIGHTNESS_PLUGINS_DIR` at it: the checksums are in the descriptors of the image.

`library` keeps its index in `/data/library` and reads PDF files with the Poppler of the image. The image also holds the models of the OCR, under CC BY-SA 4.0, in `/usr/local/share/lightness/ocr`. Mount the directory of an embeddings model on `/models/embeddings`, read-only, for the search by meaning. The model is not in the image, and the plugin downloads nothing.

Docker's default seccomp profile refuses user namespaces to a process without `CAP_SYS_ADMIN`, so the probe fails with `fork/exec /proc/self/exe: operation not permitted`. `misc/docker/seccomp.json` is Docker's default profile with `clone`, `clone3` and `unshare` allowed without conditions. Give it to the container of lightness, and nothing else:

```sh
docker run --security-opt seccomp=/etc/lightness/seccomp.json \
  -e LIGHTNESS_PLUGINS_DIR=/etc/lightness/plugins ghcr.io/bornholm/lightness
```

Prefer it to `seccomp=unconfined`, which would lift every rule of Docker's profile for the server. The host still needs Landlock and unprivileged user namespaces.

For SearXNG, the official image `searxng/searxng` listens on port 8080. Its `settings.yml` must list `json` in `search.formats` and set `server.limiter: false`. Give it the network alias `searxng` on the network of lightness, and publish no port: only lightness asks it.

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

- The server does not hold the connections of a plugin with network access to the approved destinations of the descriptor. Without network access, a tool with an external effect can transmit nothing. The checks on destinations, confirmation and unknown state are in place, but they would need an egress relay to the approved destinations, which is not written yet.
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

### Keep files

`plugin.DataDir()` returns the durable directory of the plugin, or an empty string when its descriptor gives none. A tool that needs it should say so in its error. Treat the content as a cache: an operator may delete the directory while the plugin is stopped.

### Run a background job

A plugin may declare one job, which the server runs in the background. `plugins/examples/inventory` is a complete example: its job counts the files of each location, and its tool gives the last count.

```go
plugin.ServePlugin(plugin.Plugin{
	Tools: tools,
	Job: &plugin.Job{
		Label:    "Compter les fichiers des emplacements",
		Interval: time.Hour,
		Run: func(ctx context.Context, run *plugin.JobRun) error {
			for _, location := range run.Locations {
				files, err := run.List(ctx, location.ID)
				if errors.Is(err, plugin.ErrLocationUnavailable) {
					continue // Keep what the last run learned.
				}
				if err != nil {
					return err
				}
				// run.Open(ctx, location.ID, files[0].Name) reads a file.
			}

			return nil
		},
	},
})
```

- The plugin reads files through the server, by their name in the location. It never learns the address of the storage, holds no secret and needs no network access. It cannot write.
- Each run receives the full list of its locations. Forget what you stored about a location that is no longer in it. A request for another location, or for a name such as `../x`, fails with `ErrFileRefused`.
- `run.List(ctx, location.ID, "Projets/**")` returns only the files that match one of the patterns. It takes 100 patterns at most, written as in `FieldPatterns`. The server does not open the folders that cannot match, except on S3, which has none. Check the names all the same: an older server ignores the patterns.
- `ErrLocationUnavailable` says nothing about the files. Do not take them for deleted.
- `FileInfo.Tag` changes when the content does. Compare it with the tag of the last run to skip the files that did not change.
- A run may hold 16 files open. Close each one.
- One run at a time. The tools answer calls during a run, so protect what both use.
- Call `run.Progress` during long work that asks the server nothing. The server stops the plugin when a job is silent for 10 minutes.
- A run whose requests get no answer for 30 minutes fails: the storage is taken for stuck. One listing may not take longer. The plugin keeps running, and the next runs get `ErrLocationUnavailable` for that location until the old request ends.
- Return soon after `ctx` ends. If a canceled run is still going 10 seconds after the next one is asked for, the server stops the plugin.
- The process may die at any point, for its memory for instance. Write to `DataDir` so that the next run can start from what is there.

The time limit of the tools does not apply to a job. The CPU limit of the descriptor does: set `limits.cpu_unlimited` for a job that computes a lot.

The locations come from the [read-only locations](operations.md#read-only-locations) of the administrator. The server does not run jobs yet: the settings that choose the locations of a job come next.

### Declare objects

A plugin may work on objects that people create in lightness, such as an inventory or a collection of documents. The plugin declares the type. lightness keeps the objects, checks their values, and decides who may use them.

```go
Objects: []plugin.ObjectType{{
	ID: "inventory", Label: "Inventaire", Plural: "Inventaires",
	Scopes: []plugin.ObjectScope{plugin.ScopeInstance},
	Fields: []plugin.ObjectField{
		{Name: "location", Label: "Emplacement", Type: plugin.FieldLocation, Required: true},
		{Name: "include", Label: "Fichiers à compter", Type: plugin.FieldPatterns, Default: []string{"**"}},
	},
}},
```

- A field has one of the types of the settings, `FieldListRule` aside, or one of three more. `FieldLocation` names a read-only location. `FieldPatterns` is a list of path patterns. `FieldGroup` is a list of items with fields of their own.
- In a pattern, `*` and `?` stay within one segment, and a segment `**` stands for any number of directories. Case does not count. Use `plugin.MatchPath` to apply a pattern.
- `ScopeInstance` objects are created by an administrator. `ScopePersonal` objects belong to one user, who must have the right `@personal` in the family of the type.
- `ShareWarning` is the text to show where an administrator opens the objects to a role.
- `AgentField` names a text field that tells the agent what an object is for. Its value follows the name of the object in the description of the tools.
- Never change the ID of a type.

A tool with an `ObjectType` receives in `call.Objects` the objects the caller may use, at least one. Without any, the tool is not offered to the agent, the shell or the conversation. The names of the objects follow the description of the tool, for the model. Never answer from anything else: the server cannot check that for you.

The job receives in `run.Objects` every object in use. Delete what you keep for the others. `object.Group` is an opaque value, the same for all the objects of one user and empty for the instance. `object.BindSettings` reads the settings the policies give that user. Together they let a plugin bound what each user has it do, without knowing who they are. For each object, `run.Report` sends a state, a message and counters. A report may ask for a confirmation, before many files are removed for instance. The job does not wait: a later run finds the key you gave in `object.Confirmed`. A report without that key withdraws the request and the answer it had.

`Job.Preview` shows what the job would do with one object, which may not be saved yet. It lists the locations and returns a table. It reads no file, must keep nothing, and may be called during a run.

The server keeps 12 counters of a report, and 8 columns and 500 rows of a table. It cuts longer texts.

The page of a type is in the administration, under "Plugins". See [Objects of the plugins](operations.md#objects-of-the-plugins).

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

A tool that declares no effect only computes on what it receives. The server knows nothing about the tool beyond what it declares. An undeclared effect is therefore an effect the tool must not have. `transmit` and `modify_external` trigger human confirmation and the requirement for an approved destination. Without a `network` block in its descriptor, a plugin has no network.

### Answer a call

The `Handler` receives a `plugin.Call`. It holds the tool name, the arguments already validated against `Input`, and an opaque correlation identifier that links the call to the server logs. `call.Bind(&v)` decodes the arguments.

A call also carries what the plugin needs to apply its own rules.

| Field | Content |
|---|---|
| `Settings` | The effective settings of the caller, when the plugin declares a family. `call.BindSettings(&v)` decodes them. |
| `TurnID` | The turn of the agent the call belongs to, empty outside a turn. A plugin that counts calls per turn keys on it. |
| `Deployment` | The `settings` object of the descriptor. `call.BindDeployment(&v)` decodes it. |
| `AllowedHosts` | The `network.allowed_hosts` of the descriptor. |

`call.Dialer()` returns the dialer of a plugin with network access, from the package `sdk/plugin/netguard`. Open every connection with it. `plugins/web-search` gives it to `imroc/req` through `SetDial`.

The result is a `plugin.Result`:

- `plugin.Text(s)` answers in text.
- `plugin.JSON(v)` answers in JSON. If the tool declares `Output`, the answer must match it.
- `Files` adds output files.

An error returned by the `Handler` is shown to the model as the tool's failure. It must contain nothing the model should not read. The context is cancelled when the user stops the turn or the time budget runs out. A long computation must watch it, as `plugins/render-pdf/main.go` does.

The plugin receives no token, no user identifier, no storage path and not the server's environment. It writes only to its ephemeral working directory, which is also `TMPDIR`.

### Declare a family of settings

A plugin can add a family of settings to the policies. The administrator edits its fields on the page of the instance policy and of each role, with the draft and publication of the other families. A published change applies from the next call on, without a restart. `plugin.ServePlugin` takes the tools and the family.

```go
plugin.ServePlugin(plugin.Plugin{
	Settings: &plugin.Settings{
		Label: "Recherche sur Internet",
		Fields: []plugin.Field{
			{Name: "max_results", Label: "Résultats par recherche", Type: plugin.FieldInteger,
				Default: 10, Min: new(int64(1)), Max: new(int64(20)), Combine: plugin.CombineMin},
			{Name: "domains", Label: "Domaines", Type: plugin.FieldListRule, Default: plugin.ListRule{}},
		},
	},
	Tools: tools,
})
```

| Type | Value | Control |
|---|---|---|
| `boolean` | `bool` | A choice between yes, no and the default. |
| `integer` | an integer, between `Min` and `Max` | A number. `Unit` `bytes` shows it in Kio or Mio, `milliseconds` in seconds. |
| `string` | one line of text | A text field. |
| `choice` | the `Value` of one of `Choices`, ordered from the most open to the most strict | A list. |
| `strings` | a list of lines | One line per value. |
| `list_rule` | `plugin.ListRule`, allow and deny patterns with `*` | Two lists of patterns. `rule.Allows(v)` checks a value. |

`Combine` says how the value of the instance and the value of a role make the effective value.

- `override`, the default. The role replaces the instance, which stands for the roles that set nothing.
- `min`. The smaller wins: the value of the instance is a ceiling. For a boolean, false is smaller. For a choice, the first.
- `max`. The larger wins: the value of the instance is a floor.
- `union`. For `strings`, the lists add up.

A `list_rule` always combines the same way. The role's allow replaces the instance's, within what the instance allows, and the denials of both add up.

A field neither level sets takes its default. The server checks the family when the plugin starts, and refuses a plugin whose family does not hold, with the reason. It checks each value the administrator saves. A value of a role that an earlier version of the family accepted, and the current one refuses, is ignored: the value of the instance, or the default, stands for it. So does a key of a field the plugin removed or renamed. Such a value of the instance refuses every call of the plugin, without reaching it, until an administrator saves the instance policy again, since it may be a ceiling the default would lift. The administration page flags these values. A plugin built with an earlier SDK has no family and keeps working.

The settings of a call, those of the descriptor and the allowed hosts travel besides the arguments, in a budget of 1 MiB of their own (`plugin.MaxContextBytes`). Past it, the call is refused with a message that asks an administrator to reduce them.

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

### The reference tools

`plugins/render-pdf` provides `documents.render_pdf`. It takes Markdown (headings, paragraphs, lists, bold, italic, code, simple tables), an optional title and a page size, and returns a PDF. It is written in pure Go, reads no file, opens no connection and declares no effect. Its budget is 30 seconds, about 1 MiB of input and 32 MiB of output.

`plugins/web-search` shows a plugin with network access and a family of settings. See [The web-search plugin](#the-web-search-plugin).

### Regenerate the contract

The gRPC code in `sdk/plugin/pluginv1` is committed. To regenerate it after a change to `sdk/plugin/proto/lightness/plugin/v1/plugin.proto`, install `protoc`, then run `make proto`.

```sh
make proto
```

This target first installs `protoc-gen-go` and `protoc-gen-go-grpc` into `GOPATH/bin`.
