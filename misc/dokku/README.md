# Deploying on Dokku

Dokku runs the released image, `ghcr.io/bornholm/lightness`, and builds nothing. The SQLite database lives in a persistent directory mounted on `/data`. People sign in with GitHub.

## Create the GitHub OAuth App

In GitHub, open Settings, Developer settings, OAuth Apps, and create an application with the callback URL `https://<domain>/auth/github/callback`. Keep its client ID and generate a client secret.

## Prepare the application

`setup.sh` runs as root on the Dokku host, because it gives the storage directory to uid 10001, the user of the image.

```sh
scp misc/dokku/setup.sh root@dokku.example.org:
ssh root@dokku.example.org

APP=lightness \
DOMAIN=lightness.example.org \
GITHUB_CLIENT_ID=xxxxx \
GITHUB_CLIENT_SECRET=xxxxx \
ADMIN_EMAIL=admin@example.org \
sh setup.sh
```

`ADMIN_EMAIL` must be the primary, verified address of the administrator's GitHub account. It gets the `admin` role. Several addresses go in one value, separated by commas.

The script does this:

1. It creates the application and mounts `/var/lib/dokku/data/storage/<app>` on `/data`, for the database, and `/var/lib/dokku/data/storage/<app>-workspaces` on `/workspaces`, for the files of the workspaces.
2. It keeps the application to one instance and turns zero-downtime deploys off. The previous container stops before the next one starts, so a deploy costs a few seconds without service.
3. It sets the domain and routes it to port 3000.
4. It generates the encryption key once and keeps it in the configuration of the application. Losing that key makes the tokens and secrets users stored unreadable.
5. It sets the public URL, the administrator and the GitHub provider.

You can run it again, for example to change the client secret. It keeps the key.

## Deploy a version

On the host:

```sh
dokku git:from-image lightness ghcr.io/bornholm/lightness:0.4.0
```

From the repository, the same through SSH:

```sh
make dokku-deploy DOKKU_HOST=dokku@dokku.example.org DOKKU_APP=lightness VERSION=0.4.0
```

Deploying another version is the same command with another tag. Dokku does nothing when the tag is the one already deployed: use version tags, not `latest`.

Dokku finds no `app.json` in the image, so it only checks that the container stays up. A configuration lightness refuses stops the container at once, and the deploy fails.

## TLS

Once the application is deployed and the DNS of the domain points to the host, with the `letsencrypt` plugin:

```sh
dokku letsencrypt:set lightness email admin@example.org
dokku letsencrypt:enable lightness
```

The session cookie is `Secure` because the public URL starts with `https://`. Signing in only works over HTTPS.

## Who gets in

Anyone with a GitHub account can go through the GitHub screen, but lightness lets in only the people an affiliation rule matches. A new instance has none: the administrator signs in first, then publishes rules under `/admin/affiliations`, by address or by email domain. A rule reads the primary address of the GitHub account, and only if GitHub verified it.

The administrator then declares a storage location, a model provider and the policy of each role. For workspaces kept on the host, the location is of the local kind with `/workspaces` as its root. See [operations](../../docs/operations.md).

## Other settings

Every `LIGHTNESS_*` variable of [operations](../../docs/operations.md) is set the same way:

```sh
dokku config:set lightness LIGHTNESS_MCP_ALLOWED_HOSTS=mcp.example.org
```

A secret goes in a variable of its own, and lightness is given its reference, `env:NAME`.

## Templates, skills and modules

The workspace templates, the skills and the modules of the shell are files of `/var/lib/dokku/data/storage/<app>-definitions` on the host, mounted read-only on `/definitions`. Make it the clone of a git repository, readable by everyone on the host:

```sh
git clone https://github.com/example/lightness-definitions /var/lib/dokku/data/storage/lightness-definitions
```

After a `git pull`, apply the directory from the page "Définitions" of the administration, or with:

```sh
dokku enter lightness web /usr/local/bin/lightness definitions sync
```

A new definition arrives turned off: an administrator turns it on in the administration. The layout of the directory is in [docs/operations.md](../../docs/operations.md#definitions-directory).

## Backup

Everything is under `/var/lib/dokku/data/storage/<app>` and `/var/lib/dokku/data/storage/<app>-workspaces` on the host. For a consistent archive while the instance runs:

```sh
dokku run lightness backup -o /data/backup.lightness
```

The archive lands in the storage directory. See [backup](../../docs/backup.md) for what it holds and how to restore it.
