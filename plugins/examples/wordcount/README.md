# text.word_count, a server tool built outside of lightness

This plugin adds the tool `text.word_count` to a lightness server without any
change to the server. It depends on the SDK alone
(`github.com/bornholm/lightness/sdk/plugin`), never on the packages of the
server.

## Build

```sh
cd plugins
CGO_ENABLED=0 go build -trimpath -o ../dist/plugins/ ./examples/wordcount
sha256sum ../dist/plugins/wordcount
```

`make plugins` builds it with the other plugins and writes the checksums to
`dist/plugins/SHA256SUMS`.

## Deploy

The operator copies the binary to the server, into a directory that the
account running lightness cannot write to. The operator then drops a
descriptor in `LIGHTNESS_PLUGINS_DIR`, for instance `wordcount.yaml`:

```yaml
id: wordcount
path: /opt/lightness/plugins/wordcount
sha256: <the checksum printed by sha256sum>
version: 1.0.0
limits:
  memory_bytes: 1073741824
  concurrency: 2
```

At its next start, lightness checks the checksum and the contract version,
launches the plugin in its isolation and reads its tools. The tool then
appears in the administration interface, disabled. An administrator enables it
per role, for the agent. The tool declares no external effect, so it needs no
destination and no confirmation.

## What the plugin sees

A call carries the validated arguments (`{"text": "..."}`), the files
explicitly attached to it, and an opaque correlation identifier. The plugin
never receives a token, a user identifier, a storage path or the environment
of the server. It has no network and can write only to its ephemeral working
directory.
