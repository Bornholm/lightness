# lightness

lightness is a self-hosted conversational workspace. You open workspaces where an LLM agent reads and writes files, runs scripts in a sandboxed shell and calls tools. The shell and the file system run in your browser, in a WebAssembly module. The Go server keeps the conversation, the file revisions and the access rules, and relays requests to the model providers.

The server also provides:

- sign-in through OIDC or OAuth2 (Gitea, GitLab, Google, GitHub, Keycloak);
- roles and versioned policies, assigned by email address or domain;
- three storage connectors (`local-server`, `s3`, `webdav`);
- web extensions that run in sandboxed frames, three of them built in (PDF viewer, HTML preview, agent memory);
- server plugins, Go binaries started under Linux isolation.

lightness is experimental. Each release can change the configuration, the database schema and the behavior without a migration path, and a backup archive only restores into a version with the same database schema. Do not rely on it for data you cannot lose. The [releases](https://github.com/Bornholm/lightness/releases) provide binaries and a container image.

License: AGPL-3.0-or-later.

## Run it

With Docker. The image listens on port 3000, runs as an unprivileged user and keeps its SQLite database in the `/data` volume.

```sh
docker run -d --name lightness -p 3000:3000 -v lightness-data:/data \
  -e LIGHTNESS_HTTP_BASE_URL=https://lightness.example.org \
  -e LIGHTNESS_IDPS=forge \
  -e LIGHTNESS_IDP_FORGE_ISSUER=https://forge.example.org/ \
  -e LIGHTNESS_IDP_FORGE_CLIENT_ID=client-id \
  -e LIGHTNESS_IDP_FORGE_CLIENT_SECRET_REF=file:/run/secrets/forge-client-secret \
  -e LIGHTNESS_BOOTSTRAP_ADMINS=admin@example.org \
  ghcr.io/bornholm/lightness:latest
```

Or from source, with Go 1.27.4 or later, Node.js and `zip`:

```sh
make build
bin/lightness
```

The binary reads the same `LIGHTNESS_` variables. [.env.dist](.env.dist) lists the common ones. Declare the redirect URL `<base URL>/auth/forge/callback` at your identity provider.

## First steps

The address in `LIGHTNESS_BOOTSTRAP_ADMINS` signs in as administrator, once the identity provider has verified it. Under `/admin`, in this order:

1. create a storage location and run its diagnostic (`/admin/storages`);
2. declare an LLM provider and at least one model (`/admin/llm`);
3. create a role and publish its policy (`/admin/policies`);
4. publish affiliation rules that give this role to addresses or domains (`/admin/affiliations`).

The `admin` role also allows only what its policy publishes. To create workspaces as an administrator, publish a policy for `admin` too.

## Documentation

- [Operations](docs/operations.md): configuration, identity, database, storage, models, policies, security, audit, reverse proxy, upgrades.
- [Backup](docs/backup.md): the `backup`, `restore` and `verify` commands.
- [Web extensions](docs/extensions.md): the built-in extensions, installing and approving others, the isolation model.
- [Writing a web extension](sdk/extension/README.md).
- [Server plugins](docs/plugins.md): deploying a plugin and writing one with `sdk/plugin`.
- [Remote MCP servers](docs/mcp.md): declaring a server, approving its tools, authentication, the network guard, tools in the shell.
- [Knowledge bases](docs/knowledge.md): administered and personal bases, deposited files, workspaces as sources, the tools of the agent, backups.
- [Development](docs/development.md): build requirements, the development server, tests, releases.
