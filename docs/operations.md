# Operations

This document describes how to configure and run a lightness instance. It follows the code of the current V1. Known gaps with the plan are flagged where they matter.

## Overview

`bin/lightness` is a single binary. It serves the admin pages, the API, the workspace application and the WebAssembly module, all embedded. The default command is `serve`. The maintenance commands (`backup`, `restore`, `verify`) are described in [backup.md](backup.md).

```sh
bin/lightness help
```

The process listens over plain HTTP. TLS terminates on a reverse proxy (see [Reverse proxy](#reverse-proxy)). The `GET /healthz` route answers `ok` when the database responds, and 503 otherwise.

## Environment variables

All configuration goes through variables prefixed with `LIGHTNESS_`. An invalid value stops startup with a `[FATAL]` message.

| Variable | Default | Effect |
|---|---|---|
| `LIGHTNESS_HTTP_ADDRESS` | `:3000` | Listen address of the HTTP server. |
| `LIGHTNESS_HTTP_BASE_URL` | `http://localhost:3000` | Public URL of the instance, absolute. OAuth2 callback addresses are built from it, never from the request. If it starts with `https://`, cookies carry the `Secure` attribute. A trailing slash is removed. |
| `LIGHTNESS_STORAGE_DATABASE_DSN` | `data/lightness.sqlite` | Application database. A SQLite file path, or a `postgres://` or `postgresql://` URL. |
| `LIGHTNESS_SESSION_TTL` | `12h` | Session lifetime, in Go duration format (`30m`, `8h`, `72h`). |
| `LIGHTNESS_LOGGER_LEVEL` | `info` | Log level, one of `debug`, `info`, `warn` and `error`. An unknown value falls back to `info`. |
| `LIGHTNESS_LOGGER_FORMAT` | `text` | `json` for JSON logs, any other value for text. Logs go to standard error. |
| `LIGHTNESS_BOOTSTRAP_ADMINS` | empty | Comma-separated email addresses that get the `admin` role whatever the affiliation rules say. |
| `LIGHTNESS_TOKEN_ENCRYPTION_KEY_REF` | empty | Secret reference to the key that encrypts users' LLM tokens, the [secrets typed in the administration](#secrets-typed-in-a-form), the secrets of personal locations, and the personal keys and OAuth tokens of MCP servers. Needed to type a secret in the administration, for providers in user token mode, for personal locations, and for MCP servers in a personal mode. |
| `LIGHTNESS_USER_STORAGE_ALLOWED_HOSTS` | empty | Comma-separated host names or IP addresses that personal storage locations may reach even when they resolve to an internal address. See [Network guard](#network-guard). |
| `LIGHTNESS_MCP_ALLOWED_HOSTS` | empty | Comma-separated host names or IP addresses that MCP servers may use even when they resolve to an internal address. Only these hosts may use `http://`. The OAuth endpoints of the `oauth_user` mode follow the same list. See [mcp.md](mcp.md#network-guard). |
| `LIGHTNESS_PLUGINS_DIR` | empty | Directory of the server plugin descriptors. When empty, no plugin starts. See [plugins.md](plugins.md). |
| `LIGHTNESS_DEFINITIONS_DIR` | empty | Directory that holds the workspace templates, the skills and the modules of the shell as files. See [Definitions directory](#definitions-directory). |
| `LIGHTNESS_DEFAULT_EXTENSIONS` | `true` | Installs and approves at startup the Web extensions shipped with the binary. See [extensions.md](extensions.md#built-in-extensions). |
| `LIGHTNESS_RENDER_URL` | empty | Address of a Gotenberg service. Extensions with the `render` capability then take screenshots of published pages and print them to PDF. See [Rendering pages](#rendering-pages). |
| `LIGHTNESS_RENDER_CALLBACK_URL` | `LIGHTNESS_HTTP_BASE_URL` | Address where Gotenberg reaches lightness, on the network they share. |
| `LIGHTNESS_RENDER_TIMEOUT` | `60s` | Longest a rendering may take. |
| `LIGHTNESS_PLUGINS_INSECURE_DEV` | `false` | Starts plugins even when isolation cannot apply. For development only. |
| `LIGHTNESS_IDPS` | empty | Comma-separated names of the identity providers. |
| `LIGHTNESS_IDP_<NAME>_TYPE` | `oidc` | `oidc` or `github`. |
| `LIGHTNESS_IDP_<NAME>_LABEL` | the name | Text of the sign-in button. |
| `LIGHTNESS_IDP_<NAME>_ISSUER` | empty | OIDC issuer URL. Required for the `oidc` type, ignored for `github`. |
| `LIGHTNESS_IDP_<NAME>_CLIENT_ID` | empty | OAuth2 client ID. Required. |
| `LIGHTNESS_IDP_<NAME>_CLIENT_SECRET_REF` | empty | Secret reference to the client secret. |
| `LIGHTNESS_IDP_<NAME>_SCOPES` | `openid,profile,email` | Comma-separated requested scopes. `oidc` type only. |

Without an identity provider, the server starts and writes a warning to its logs. The sign-in page then says that nobody can sign in.

## Secret references

The configuration holds no secret, only references, which the server resolves when it needs them. The database holds references too, and the secrets typed in a form, encrypted. There are two forms of reference.

- `env:NAME` reads the environment variable `NAME`. A missing variable is an error.
- `file:/path` reads the file. Trailing line endings are removed.

```sh
install -m 600 -o lightness /dev/null /etc/lightness/forge-client-secret
printf '%s' "secret-du-client" > /etc/lightness/forge-client-secret
export LIGHTNESS_IDP_FORGE_CLIENT_SECRET_REF=file:/etc/lightness/forge-client-secret
```

The administration pages take the same references, or the secret itself (see [Secrets typed in a form](#secrets-typed-in-a-form)). A reference field rejects a value that is not of the form `env:` or `file:`. The client secret of an identity provider is read at startup. The others are read on each use, so a changed file applies without a restart.

The user token encryption key is 32 bytes, written as 64 hexadecimal digits.

```sh
openssl rand -hex 32 > /etc/lightness/token-key
chmod 600 /etc/lightness/token-key
export LIGHTNESS_TOKEN_ENCRYPTION_KEY_REF=file:/etc/lightness/token-key
```

If you lose this key, the tokens and secrets already stored become unreadable. Users will have to link their account to the provider again, and type the secrets of their personal storage locations again. An administrator will have to type again the secrets of the administered locations, of the LLM providers and of the MCP servers.

### Secrets typed in a form

The credentials of a storage or read-only location, the API key and the OAuth2 client secret of an LLM provider, and the secret and the OAuth client secret of an MCP server each have two fields in the administration. One is enough.

- Typed in the form, the server encrypts the secret with AES-GCM under the key of `LIGHTNESS_TOKEN_ENCRYPTION_KEY_REF`, and stores only the encrypted value. The page never shows it again. Its field stays empty, and an empty field keeps the stored value. Without a valid key, the field is disabled.
- Given by a reference, the server reads it at each use.

Saving a reference removes the typed secret, and typing a secret removes the reference. With both, the typed one wins. A secret that is not required has a box to remove it.

The client secrets of the identity providers stay in the configuration, by reference only.

## Identity providers

Each name listed in `LIGHTNESS_IDPS` reads its `LIGHTNESS_IDP_<NAME>_*` variables. The name is uppercased, and `-` or `.` become `_`. So `ma-forge` reads `LIGHTNESS_IDP_MA_FORGE_*`. Several providers can coexist, each with its own button.

The callback address to register with the provider is `<LIGHTNESS_HTTP_BASE_URL>/auth/<name>/callback`, with the name in lowercase.

Sign-in uses the authorization code flow with PKCE and `state`. The `oidc` type adds a `nonce` and checks the ID token. A person is identified by the issuer and subject pair, never by their email. The email serves only for affiliation, and only if the provider has verified it. An unverified email matches no rule.

OIDC discovery happens at the first sign-in, not at startup. An unreachable provider therefore does not prevent the server from starting.

### Gitea

In Gitea, create an OAuth2 application (user or organization settings, Applications section). Set the callback address to `https://lightness.exemple.fr/auth/forge/callback` and keep the client confidential.

```sh
export LIGHTNESS_IDPS=forge
export LIGHTNESS_IDP_FORGE_LABEL="Forge de l'organisation"
export LIGHTNESS_IDP_FORGE_ISSUER=https://forge.exemple.fr/
export LIGHTNESS_IDP_FORGE_CLIENT_ID=identifiant-donne-par-gitea
export LIGHTNESS_IDP_FORGE_CLIENT_SECRET_REF=file:/etc/lightness/forge-client-secret
```

The issuer must match the `issuer` field of the discovery document character for character. Check it before you configure.

```sh
curl -s https://forge.exemple.fr/.well-known/openid-configuration | jq -r .issuer
```

Depending on its version, Gitea puts the email only in the `userinfo` response. lightness reads it when the ID token has no email or no `email_verified` flag.

### GitLab, Google and other OIDC providers

The `oidc` type covers any provider that publishes a discovery document. Only the issuer and the client change.

```sh
export LIGHTNESS_IDPS=gitlab,google
export LIGHTNESS_IDP_GITLAB_ISSUER=https://gitlab.com
export LIGHTNESS_IDP_GITLAB_CLIENT_ID=identifiant-gitlab
export LIGHTNESS_IDP_GITLAB_CLIENT_SECRET_REF=env:GITLAB_CLIENT_SECRET
export LIGHTNESS_IDP_GOOGLE_ISSUER=https://accounts.google.com
export LIGHTNESS_IDP_GOOGLE_CLIENT_ID=identifiant-google
export LIGHTNESS_IDP_GOOGLE_CLIENT_SECRET_REF=env:GOOGLE_CLIENT_SECRET
```

For GitLab, the application must have the `openid`, `profile` and `email` scopes. For a self-hosted GitLab instance or a Keycloak, the issuer is the URL of the instance or realm, as given by the `issuer` field of the discovery document.

### GitHub

GitHub speaks only OAuth2. The `github` type needs neither issuer nor scopes.

```sh
export LIGHTNESS_IDPS=github
export LIGHTNESS_IDP_GITHUB_TYPE=github
export LIGHTNESS_IDP_GITHUB_LABEL=GitHub
export LIGHTNESS_IDP_GITHUB_CLIENT_ID=identifiant-de-l-application-oauth
export LIGHTNESS_IDP_GITHUB_CLIENT_SECRET_REF=file:/etc/lightness/github-client-secret
```

Create an OAuth App in the GitHub developer settings, with the callback URL `https://lightness.exemple.fr/auth/github/callback`. lightness requests the `read:user` and `user:email` scopes. The stored issuer is `https://github.com`, and the subject is the numeric account ID. Only the primary address counts, with its verification status. A verified secondary address does not open the affiliation of its domain.

The `github` type targets github.com. GitHub Enterprise Server addresses cannot be set through environment variables.

## First administrator and recovery

The only built-in role is `admin`. It gives access to the `/admin` pages. The administrator creates the other roles.

`LIGHTNESS_BOOTSTRAP_ADMINS` gives the `admin` role to specific addresses, provided the identity provider has verified them. These addresses take precedence over the affiliation rules. This is how you get into a new instance, and how you regain control after rules that lock everyone out. If you remove an address from the variable and restart, that address loses the role on its next request.

The `admin` role follows policies like any other role. As long as no policy is published for it, an administrator can administer but cannot create a workspace or choose a model.

## The administration

`/admin` opens on an overview. It lists what waits for you: unpublished drafts of policies and affiliations, providers whose model listing fails, extensions to approve. It follows the four steps of the setup, gives four figures (accounts, open workspaces, declared models, refusals over 24 hours) and the latest configuration changes from the audit log.

The side navigation groups the pages under Accès, Modèles et outils, Contenus and Infrastructure. An entry shows a count, or what waits on its page: « brouillon », « N erreurs », « N à approuver ». Ctrl K, or the search field of the navigation, opens « Aller à », which finds a page, a role, a provider or a model as you type.

## Database

The application database holds users, sessions, rules, policies, the LLM catalog, workspaces and their revisions, conversations, extensions and the audit log. Workspace files live in the storage locations, not in the database.

### SQLite

SQLite is the default. The path can be relative to the current directory. The parent directory is created with `0750` permissions. The database opens in WAL mode, with foreign keys on and a single connection. The `-wal` and `-shm` files next to the database are part of it.

```sh
export LIGHTNESS_STORAGE_DATABASE_DSN=/var/lib/lightness/lightness.sqlite
```

### PostgreSQL

A DSN that starts with `postgres://` or `postgresql://` selects PostgreSQL. The database must exist. The account must be able to create tables.

```sh
export LIGHTNESS_STORAGE_DATABASE_DSN='postgres://lightness@db.exemple.fr:5432/lightness?sslmode=verify-full'
```

The password can come from `~/.pgpass` or `PGPASSWORD` instead of the URL.

### Schema

Every command (`serve`, `backup`, `restore`, `verify`) creates and updates the schema when it opens the database. There is no `migrate` command. The update adds tables and columns. It does not remove any.

## Storage locations

A storage location is a place where workspace files live. The administrator manages them in `/admin/storages`. A location has a name, a connector type, a configuration, an optional quota and an enabled or disabled state. The type cannot change after creation.

| Type | Field | Required | Purpose |
|---|---|---|---|
| `local-server` | `root` | yes | Directory on the server, created with `0750` permissions. POSIX systems only. |
| `s3` | `endpoint` | yes | Host and port, without scheme, for example `s3.exemple.fr:9000`. |
| `s3` | `bucket` | yes | Existing bucket. lightness does not create it. |
| `s3` | `prefix` | no | Key prefix reserved for lightness, to share a bucket. |
| `s3` | `region` | no | Service region. |
| `s3` | `secure` | no | `false` for HTTP. Any other value, or no value, gives HTTPS. |
| `s3` | `access_key` | yes | Access key, typed or given by a reference. |
| `s3` | `secret_key` | yes | Secret key, typed or given by a reference. |
| `webdav` | `url` | yes | URL of the collection reserved for lightness. It is created on the first write if it does not exist. |
| `webdav` | `username` | no | User, for Basic authentication. |
| `webdav` | `password` | no | Password, typed or given by a reference. |

The quota, in bytes, caps a workspace on this location. Zero leaves the limit to the policy.

After saving, run the diagnostic. It writes, publishes, reads back and then deletes a test object. The failure message names the host or path at fault, never the credentials.

You cannot delete a location that still holds workspaces. Disable it instead. Deleting a location does not touch its content.

In a location, each workspace lives in a folder named after it: the slug of its name and a short random identifier, such as `rapport-annuel-2026-k3x9q2`. The person who creates the workspace may put it in a sub-folder, typed in the « Dossier » field of the creation form. `Clients/Été 2026` becomes `clients/ete-2026`: every segment turns into lowercase ASCII letters, digits and dashes. A sub-folder is relative, has no `..`, has 8 levels at most, and does not start with `ws`, `kb` or `diagnostic`, which lightness keeps for itself. A workspace never goes inside the folder of another one, nor of a deleted one whose files are still there: that folder becomes free once its cleanup succeeded. Renaming a workspace keeps its folder.

lightness keeps its own data in the `.lightness/` folder of the workspace folder. Contents are stored by SHA-256 hash in `objects/`, pending uploads in `staging/` and a copy of each manifest in `revisions/`. Workspaces created before version 0.18 keep the former layout, `ws/<id>/` with the same three folders, and have no readable files.

Deleting a workspace first makes it inaccessible in the database, then removes its whole folder from the location, files added there by another tool included. The deletion form says so and names the folder. A failed cleanup shows in `/admin/storages`, where the administrator can retry it.

### Readable and synchronised files

A location may also hold the files of each workspace under their real names, in the workspace folder, next to `.lightness/`. Someone who opens the location with another tool, such as the Nextcloud client or the web interface of the WebDAV service, sees `notes/réunion du 3.md` and not a digest. The « Fichiers lisibles et synchronisés » box turns it on. It is checked by default for a new personal location and unchecked for an administered one. The contents then take twice their size on the location.

lightness stays the authority, and the synchronisation goes both ways:

- After each saved revision, the server writes the changed files to the folder and removes the ones the workspace removed. It never writes over, nor removes, a file changed in the folder since it last wrote it, and never removes anything of the folder to make room: a directory of the folder where the workspace now has a file of the same name stays, and that file reaches the folder once someone removes the directory there. Before writing, it reads the folder again, and a file changed there in the meantime is left to the synchronisation. A change made in the folder during the last few writes themselves, after that second reading, can still be written over: no location offers a conditional write. A write cut short by a restart or by an unreachable location catches up when the server starts again. A write that fails is only logged, as a warning naming the workspace: the person sees the file missing from the folder, not why.
- The choice of a new folder is serialised within one server process. Run a single instance per database.
- When the workspace opens, and with the « Synchroniser » button of the file panel, the tab asks the server what changed in the folder since the last agreement. It applies those changes to its files and saves them as a revision, attributed to `sync` in the history. The agent must read such a file again before changing it.
- A file changed on both sides keeps both versions. The version of lightness stays at its path, and the version of the folder arrives next to it as `name (<location name>).ext`. Both end up in the folder.
- A file removed from the folder is removed from the workspace, unless lightness changed it since. When at least 5 files and at least half of the files of the workspace disappear at once, nothing is removed: the tab says how many files are missing and asks for a confirmation. It also asks, whatever the number of files, when the folder itself is missing or holds nothing at all.
- A file of the folder larger than `max_file_bytes` of the policy stays out of the workspace, and the tab names it. So do a name the workspace cannot hold, such as a segment longer than 255 bytes, and a file where the workspace has a directory, or the reverse. A file the location fails to read is named too, and the next synchronisation tries it again. Names written decomposed, as macOS does, are composed (Unicode NFC); when the folder holds both forms of one name, the second is named and stays out. On a directory of the server, symbolic links are left out, and no read, write or removal follows a link that leads out of the root.
- lightness tells a change in the folder by the version the location gives each file. For WebDAV it combines the ETag, the date and the size. For S3 it is the ETag. For a directory of the server it is the date, to the nanosecond, and the size. A WebDAV service that gives neither an ETag nor a date, a disk that keeps dates to the second, or a copy that keeps the date of its source (`cp -p`, `rsync -t`), can hide a change that keeps the size. Nextcloud gives an ETag.

The server does not watch the folder. A change made there comes back at the next opening of the workspace or at the next « Synchroniser ».

Who can create a workspace on a location is set in the policies, resource `storages`.

### Read-only locations

A read-only location is a tree of files that the background job of a plugin may read. The administrator manages them in `/admin/read-locations`, apart from the storage locations, whose root is often a directory kept for lightness. They use the same connectors, fields and [secrets](#secrets-typed-in-a-form), and hold no workspace. "Reprendre une connexion" fills the form with the connection of a storage location. A password typed there is reused, without being shown.

lightness only lists and reads there. The diagnostic lists every file, reads the start of the first one, and says how many there are. After 40 seconds of listing, it stops there and says how many files it saw. The job of a plugin has 30 minutes for a listing, and a preview one minute. On `webdav`, a listing takes one request for each folder, eight at a time. A collection of documents only opens the folders its patterns can match: with `Projets/**`, the rest of the location costs nothing. A pattern that starts with `**/` opens them all.

A root that does not exist is an error. lightness does not create it, and a plugin does not take its files for deleted. On S3, a prefix without any object cannot be told from an empty one.

A `local-server` root is given by its absolute path. Links are left out, as for a storage location.

A location that an object of a plugin names cannot be deleted. Disable it instead, or change the object first.

### Google Drive of the users

A user can link their own Google account, give a folder of their Drive to a collection of documents, and keep workspaces in another. lightness uses the Drive API. It asks for the `drive.readonly` right to index, and for the `drive` right, in a separate consent, once a user wants workspaces there. The administrator first declares an OAuth client:

1. In a Google Cloud project, enable "Google Drive API".
2. Configure the consent screen, with the scopes `https://www.googleapis.com/auth/drive.readonly` and `https://www.googleapis.com/auth/drive`.
3. Create an OAuth client of type "Web application". Its redirect URI is `<LIGHTNESS_HTTP_BASE_URL>/google/callback`, which the administration page shows. In 0.37.0 it was `/read-locations/google/callback`: change it at Google when you update.
4. In `/admin/read-locations`, give the ID and the [secret](#secrets-typed-in-a-form) of the client under "Google Drive des utilisateurs".

The instance needs `LIGHTNESS_TOKEN_ENCRYPTION_KEY_REF` to seal the tokens. Then:

- To index, a user who has the right to personal objects opens "Mes emplacements en lecture", links their account, and creates a location with the link of a folder. Without a link, the location is their whole Drive.
- To keep workspaces, a user who has the right to personal storage locations opens "Mes emplacements", lets lightness write, and creates a location. Without a link, lightness creates a folder named `lightness`.

Both scopes are restricted ones for Google. Three cases follow from that.

- An app internal to a Google Workspace organization needs no verification, and only its members can link an account.
- An external app that Google has not verified shows a warning to the user and accepts 100 users at most.
- An external app left in the "Testing" status loses its refresh tokens after 7 days. Users would link their account again each week. Move it to "In production".

Google's terms for AI tools ask a tool that reads Drive "for indexing, embedding, or querying by an AI model" to go through Google's own MCP server from 1 February 2027. They except the internal use of a Workspace organization. lightness uses the Drive API. Read these terms before you open the feature to external accounts.

- Google exports a Docs file as `.docx`, a Sheets file as `.xlsx` and a Slides file as `.pdf`, up to 10 MB. The job lists a larger one as unreadable and goes on with the others. Shortcuts, forms and drawings are left out.
- When two files of a folder have the same name, the oldest keeps it. The others get the end of their identifier, as in `notes (-x8Kq2Zw).md`.
- A listing takes one request for 40 folders, or for each 1,000 files. When Google refuses requests for their rate, lightness waits and tries again three times, then ends the run. The next run goes on.
- When Google no longer renews a token, the page of the user asks them to link the account again. The index stays until then. lightness cannot tell a token that expired from one the user took back in their Google account: to erase the index, they unlink the account in lightness.
- Unlinking revokes the token at Google and deletes the tokens, the read-only Google Drive locations of the user and the index of their documents. The locations of workspaces stay, and open again once the same account is linked. Removing the client in the administration does the same for everyone. A new client ID revokes and deletes the tokens but keeps the locations, and each user links their account again. When Google does not answer, the tokens are deleted all the same, and the log says that one was not revoked.

For the workspaces:

- `drive` gives access to the whole Drive. lightness writes only in the folder of the location. The narrower `drive.file` would hide the files the user puts there by hand.
- lightness updates a file in place, so its shares and its version history in Drive stay. A file it removes goes to the trash of Drive, which Google empties after 30 days.
- Google Docs, Sheets and Slides do not appear in a workspace. Writing them back from a `.docx` would lose formatting and comments. Word, Excel, PDF and text files do appear.
- When two files of a folder have the same name, the workspace has the oldest. A name with a slash is left out.
- The location keeps the identifier of its folder. When the folder is in the trash, or another account is linked, the workspaces fail to open or to synchronise, and lose nothing.
- A saved file takes about five requests to Google before the save answers. The readable copy takes about seven more, in the background. A first save of many files takes longer than on a disk or a WebDAV service of your network.

### Objects of the plugins

A plugin may work on objects that people create, such as an inventory of files. Each type has a page in the administration, under "Plugins", for the objects of the instance. Without a plugin that declares a type, nothing appears.

- The form shows the fields the plugin declares. "Voir l'aperçu" lists what the plugin would do with the values typed, before anything is saved.
- The background job of the plugin runs when the server starts, at its interval, when an object changes and with "Synchroniser". A change stops the run in progress, and the next one starts at once. After a change of a personal object, the run in progress first has a minute to itself. A failed run starts again after five minutes, or after the interval if it is shorter.
- A plugin may ask for a confirmation, before it removes many files for instance. The page shows the question. The answer goes with the next run.
- An object that a new version of the plugin no longer accepts is kept and set aside, with the reason. No job or tool receives it until you correct it.

Each type is a family of the policies. A role sees no object until its policy allows it, by name or with `*`. The right is read-only, and is checked at each call. A tool that works on objects does not appear to a role without any.

Under the message, and in the settings of a workspace, the user can take out the objects its agent does not need. A new object is used by default. The choice waits for the end of an open turn.

#### Keep an object to some models

"Réserver à certains modèles", in the form of an object of the instance, names the only models that may read it. A provider that lists its models can be named as a whole. The role must allow the models too.

- Such an object is off in every workspace until its user turns it on, existing workspaces included.
- Turned on, it leaves only its models in the list of the workspace. Several objects leave the models they have in common. If a single model is left, lightness selects it. If none is left, the object stays off.
- The server checks the rule before each call to a model, summaries included. A rule changed during a turn stops that turn at its next step.
- What the agent read stays in the conversation, and lightness sends the conversation at every step. The rule therefore holds once the object is turned off, disabled or deleted, until `/reset`.
- The list you save applies at once to the conversations that hold excerpts. If you lift the restriction, any model may read them.

The rule does not follow the text out of the conversation. An agent may copy an excerpt into a file of the workspace, which any model can read after a reset. lightness has no record of the searches made before this version: reset the conversations that used an object before you restrict it.

#### Personal objects

A plugin may also let users make objects of their own, on a page of the side navigation. The reserved ID `@personal` in the family of the type grants this. `*` does not. The form of the policies shows it as "Créer les siens".

- A personal object serves its owner alone. Nobody else sees it, administrators included.
- It names only the read-only locations of its owner, in "Mes emplacements en lecture" (`/read-locations`). They take the `s3` and `webdav` types, and [Google Drive](#google-drive-of-the-users) when the instance has a client for it. They seal their secrets and go through the [network guard](#network-guard), as personal storage locations do. They need `LIGHTNESS_TOKEN_ENCRYPTION_KEY_REF`. A user may start one from the connection of their storage location, password included.
- A user keeps 10 read-only locations and 50 objects of a plugin at most.
- When the right goes away, the next job leaves the objects out and the plugin forgets them. Their owner still sees and deletes them. The same happens to the objects of a blocked user.
- A plugin may bound what each user has it work on, in its family of settings. `library` bounds the number of documents and their total size.

### Personal storage locations

A user can also add their own remote storage, in "Mes emplacements" (`/storages`). The page is « Stockage » in the side navigation, or in the bar at the bottom of a phone. It is also linked from the workspace creation form. There they create a location, run its diagnostic, disable it, enable it again and delete it.

- Only the `s3` and `webdav` types are offered, and [Google Drive](#google-drive-of-the-users) when the instance has a client for it. A personal location never uses `local-server` or any connector that reads the disk of the server.
- The `s3` type always uses HTTPS. Its `secure` field does not exist for a personal location. The `webdav` URL must start with `https://`.
- A user keeps 10 personal locations at most.
- A personal location belongs to the user who created it. Nobody else sees it, picks it or changes it. A request on the location of another user gets the same answer as a request on a location that does not exist.
- The administrator does not see personal locations in `/admin/storages`, and cannot change, check or delete them there.
- The workspace creation form shows the allowed administered locations under "Proposés par l'administrateur" and the user's enabled locations under "Mes emplacements".
- Disabling a location closes its workspaces until it is enabled again. Deleting a location that still holds workspaces is refused. Deleting a location never touches its content.
- The size limits of the policies apply to workspaces on a personal location as on any other. A personal location has no quota of its own.

The user types the secrets (S3 access key and secret key, WebDAV password) in the form. The server encrypts them with AES-GCM under the key of `LIGHTNESS_TOKEN_ENCRYPTION_KEY_REF`, the same mechanism as for LLM tokens, and stores only the encrypted value. A secret is never sent back to the browser. Its field stays empty, and an empty field keeps the stored value. Secrets never go to the logs, to error messages or to the audit log.

Without `LIGHTNESS_TOKEN_ENCRYPTION_KEY_REF`, personal locations are unavailable. The page says so and offers no form, and the workspaces already on a personal location cannot open their files. If the key changes, the stored secrets become unreadable. The diagnostic then asks the user to type them again.

Who may use personal locations is set in the policies, with the reserved ID `@personal` of the `storages` family (see [Right to personal locations](#right-to-personal-locations)).

### Network guard

The address of a personal location comes from a user. Without a guard, a user could make the server reach its own loopback interface, the private network it sits in, or the metadata service of its cloud. Every connection of a personal location therefore goes through a guard.

- The guard resolves the host name when the connection opens, not only when the form is saved.
- It refuses the connection if any resolved address is not public. It refuses loopback, private, link-local, shared (CGNAT), documentation, multicast and reserved ranges, in IPv4 and IPv6. That covers `169.254.169.254`, `100.100.100.200` and `fd00:ec2::254`. An IPv6 address that carries an IPv4 address (mapped, NAT64, 6to4) is judged on the IPv4 address.
- The connection goes to the address that was checked, and the dialer checks the address of the socket once more before it connects. A name that answers with a public address first and a private one next (DNS rebinding) is refused.
- It never goes through an HTTP proxy, so the checked address is the one connected to.
- It only speaks HTTPS, with TLS 1.2 at least.
- WebDAV follows a redirect only within the same origin. The S3 client follows no redirect.

`LIGHTNESS_USER_STORAGE_ALLOWED_HOSTS` admits precise internal hosts, for example an S3 service of the organization on its private network.

```sh
export LIGHTNESS_USER_STORAGE_ALLOWED_HOSTS=s3.interne.exemple.fr,dav.interne.exemple.fr
```

An entry is a host name or an IP address, compared without case and without port. A host in the list skips the address check, not HTTPS. Administered locations do not go through the guard. They keep their behavior, proxy included.

## LLM providers and models

You manage the catalog in `/admin/llm`. The page lists the providers on the left, each with its state: in service, disabled, or in error when its last model listing failed. The provider you pick opens on the right, in four tabs. « Modèles » holds the declared models and, for a provider that lists its own, the discovered ones. « Connexion » holds the type, the address and the authentication, « Découverte » the model listing, « Avancé » the session header and the deletion. Each tab saves its own fields only.

« Tester la connexion » asks the provider for its model list at once, with the credential of its authentication mode, and says how many models came back or why it failed. A provider in `user_token` mode is tested with the token of the administrator, who has to link their account first. The `anthropic` and `gemini` types have no such listing, and the button says so.

A provider has a name, a type, a base URL, an authentication mode and a state. The available types come from the genai library. They are `openai`, `openai-responses`, `mistral`, `openrouter`, `anthropic` and `gemini`. The `openai` type fits any OpenAI-compatible API.

There are two authentication modes.

- `api_key` uses an instance key, [typed or given by a reference](#secrets-typed-in-a-form).
- With `user_token`, each user links their own account through an OAuth2 flow with PKCE, and the relay sends their access token as `Authorization: Bearer`. This mode exists only for `openai`, `openai-responses`, `mistral` and `openrouter`. It requires `LIGHTNESS_TOKEN_ENCRYPTION_KEY_REF`.

In `user_token` mode, the provider declares an OAuth2 client separate from the sign-in one. It gives an issuer with discovery or both the authorization and token URLs, the client ID, its secret, an audience and scopes. The audience goes into the `audience` and `resource` parameters of the authorization request. The callback address to register is `<LIGHTNESS_HTTP_BASE_URL>/llm/<provider id>/callback`. The ID is shown under the provider name once the provider is saved. The lightness sign-in token is never sent to the LLM provider.

A model belongs to a provider. It has the name the provider gives it, a label, a context window and a maximum output smaller than the window. The window is used to compute compaction. A model shows up for a user only if their role's policy allows it, resource `models`. A disabled provider or model is no longer offered, and a send that targets it is rejected with the `model_not_allowed` error. There is never a fallback to another model.

A model may accept images. Check « Le modèle accepte les images » when you add it, or turn on the « Images » switch on its row. Such a model sees the screenshots and pictures that extension tools return, the 4 latest of the conversation. Any other model gets the path of each picture and a note saying it does not see it. For the models a provider discovers, the box « Les modèles découverts acceptent les images » in the « Découverte » tab sets this for all of them. A provider refuses a request with an image for a model that does not read images: check the box only for models that do.

The relay rejects any redirect from the provider to an origin other than its base URL.

Every request to a provider carries the user agent `lightness/1`.

### Session header

Some providers ask each request to name its conversation, for their routing and their prompt cache. OpenCode Go is one: it answers `MissingSessionID` to a chat request without `x-opencode-session`. Give the name of that header in « Nom de l'en-tête de session », in the « Avancé » tab of the provider. lightness then sends it on every chat request, with a value that stays the same for a workspace and differs from one workspace to the next. The value is a digest of the workspace identifier, so the provider can tell conversations apart and cannot find the workspace from it. Left empty, the field sends nothing. The form refuses the headers that carry a credential or shape the request, such as `Authorization` or `Content-Type`.

### Model discovery

A provider can list its models itself instead of having you declare them one by one. Tick « Demander au fournisseur la liste de ses modèles » in its « Découverte » tab. lightness then reads `GET <base URL>/models`, the listing OpenAI defines, with the credential of the authentication mode. Only the `openai`, `openai-responses`, `mistral` and `openrouter` types have this listing.

- With `api_key`, the listing is read with the instance key and is the same for everybody.
- With `user_token`, each user gets the models the provider grants to their own account, read with their own token. Until they link their account, their catalog shows one entry for the provider, "Relier mon compte pour voir les modèles". Sending a message with it selected opens the linking.

The identifier of a discovered model is `<provider id>/<model name>`. The forms of the administration show and accept a readable name instead, such as `xolo/mistral-large`, made from the name of the provider. Of two providers with the same name, the newer gets a number, as in `xolo-2`. lightness saves the identifier, so renaming a provider changes no rule. The files of the definitions directory take the identifier only; the page of the provider shows it. A model you declare on a provider that lists its own keeps its identifier in the forms, since the provider may list the same name. A policy grants every discovered model of a provider with `<provider name>/*` in its form, which the policy editor offers as "Tous les modèles découverts de" the provider. It can also name models one by one, and deny some by name or a whole provider with the same pattern. The `*` of the models family covers discovered models too. The policy and the provider both have to agree: a model the policy allows shows up only if the provider lists it for that user. The « + Ajouter » fields of the policy editor suggest each model the provider gives the administrator at that moment, to allow or to deny, so a role can get a few of them. With a user token the list is the one of the administrator who edits, and another user may be given other models. A model the policy names and the provider no longer lists keeps its pill, with a dashed edge. The provider page shows the same list under « Découverts chez le fournisseur ». « Déclarer » fills the form to add the model with the sizes the provider gives, so you can change them.

The label, the context window and the maximum output come from the listing when it follows the OpenRouter format (`name`, `context_length`, `top_provider.max_completion_tokens`). The two default sizes of the form apply to a model whose listing gives none. A model that declares no text output, or that a Xolo gateway marks as a `decision` model, is left out.

lightness keeps a listing for 5 minutes, per user in `user_token` mode. When the provider stops answering, the last listing serves for up to an hour, and a provider that fails is asked again after 30 seconds at the earliest. A refusal (401 or 403) drops the listing at once. Saving the provider drops every listing. The listing is capped at 2 MiB and 500 models, and its request never follows a redirect to another origin.

Models declared by hand and discovered models can coexist on one provider. Turning discovery off makes the discovered models unavailable. The conversations that used them stay readable.

With a Xolo gateway and a Gitea forge, declare the provider in `user_token` mode with the forge as issuer and the scopes `openid profile email`, and turn on `XOLO_HTTP_AUTHN_OAUTH2TOKEN_ENABLED` on the gateway so that it accepts the access tokens of the forge. Each person then uses the models and the quotas of their own Xolo account.

## Affiliations

Affiliation rules decide who gets in, and with which role. You manage them in `/admin/affiliations`.

- A rule has a selector, either an exact email address or an exact domain. A domain does not cover its subdomains.
- An active rule grants a role. An inactive rule explicitly denies.
- Rules are ordered. The first one that matches decides. If none matches, access is denied.
- An email the identity provider has not verified matches nothing.

The administrator edits a draft, simulates it on an address, then publishes it. When a deny rule hides a lower rule that would have granted access, the simulation flags it. A published version also applies to open sessions, from their next request. Each protected request re-evaluates affiliation and policies.

## Users

The page `/admin/users` lists everyone who signed in at least once. For each account it shows the role the affiliation rules give it now, the first and the last sign-in, the last visit, how many workspaces it has and how many it created, the size of those it has, and the date one of them last changed. The last visit is kept to five minutes. The search filters on the name and the email address.

"Bloquer" closes the sessions of an account at once and refuses its next sign-ins, whatever the affiliation rules say. The person lands on the sign-in page with a message that says the account is blocked. Their workspaces, files and conversations stay as they are, and "Débloquer" gives the access back. A refused sign-in does not change the dates of the account. The audit log records both actions as `user.block` and `user.unblock`, with the identifier of the account, which the page shows under the address.

An administrator cannot block their own account. A bootstrap administrator of `LIGHTNESS_BOOTSTRAP_ADMINS` cannot be blocked either: remove the address from the configuration first.

Blocking acts on one account of one identity provider. To keep a whole domain or an address out, use the affiliation rules.

## Roles and policies

You create roles in `/admin/policies`. A role ID is made of lowercase letters, digits, `-` and `_`. Deleting a role does not fix the affiliation rules that point to it.

A policy is a versioned document, for the instance or for a role. Like affiliations, it goes through a draft and then a publication. It carries an allow list and a deny list per resource family, and execution limits.

| Document key | Resource | Expected IDs |
|---|---|---|
| `models` | LLM models | catalog IDs |
| `storages` | storage locations | location IDs, and `@personal` for personal locations |
| `templates` | workspace templates | template keys |
| `tools` | core tools | `shell_exec`, `read_file`, `write_file`, `list_dir`, `load_skill` |
| `shell_commands` | shell commands | command names, for both the agent and the terminal |
| `extensions` | Web extensions | extension IDs |
| `server_tools_agent` | server tools offered to the agent | qualified IDs, for example `documents.render_pdf` or `amx.search` |
| `shares` | public links | `conversation` and `file` |
| `server_tools_shell` | server tools exposed to the shell, for the agent and the terminal | qualified IDs of tools without external effect, for example `amx.search`. See [mcp.md](mcp.md#tools-in-the-shell) |

`*` in an allow list grants the whole family. The editor shows it as « Tout ».

### The policy editor

The editor has one row per family, with what the role allows and what it denies. Each identifier is a pill. Untick a pill to remove it at the next save. The « + Ajouter » field of a column takes one or more identifiers, separated by commas or spaces, and suggests those the server knows. On a role, what the instance policy denies shows greyed in the deny column. A pill the draft adds to the published version has a blue ring.

You type the limits in their unit: seconds, Kio or Mio. An empty field shows, greyed, the default value for a role, and « aucun plafond » for the instance. A limit the draft changes is highlighted, with the published value under it.

The column on the right has four parts.

- « Changements depuis vN » lists what the draft adds, removes or changes from the published version.
- « Tester une demande » takes a family and an identifier, and gives the decision of the draft and of the published version, with the level that refused. For a role, the published instance policy takes part.
- « Qui reçoit ce rôle » lists the published affiliation rules that give the role, and how many accounts have it today.
- « Versions » lists every version. « Restaurer » copies an earlier version into the draft, which you then read and publish.

« Abandonner le brouillon » deletes the draft. The published version stays in force.

### Right to personal locations

The reserved ID `@personal` in the `storages` family grants the use of personal storage locations. The form shows it as "Emplacements personnels". `*` does not grant it, so a role that allowed every location before this right existed does not get it. A role must check it explicitly.

- A role without `@personal` cannot create, change or check a personal location.
- The instance can deny `@personal` to everyone.
- When the right goes away, the workspaces on personal locations close, as they do on an administered location withdrawn from the role. Opening one is refused with the decision of the policy (`role_not_allowed`, `role_deny` or `instance_deny`). The workspaces stay listed, and the user can still delete them, and disable or delete their locations.
- The ID of a personal location in an allow or deny list has no effect. Only `@personal` counts.

### Public links

A user whose role allows it can share a conversation or a file with people who have no account. The family `shares`, "Partage public" in the form, decides: `conversation`, `file`, or `*` for both. Nobody can share until a role allows it, and the instance can deny it to everyone.

- The address, `/s/` and 256 random bits, is the only credential. Whoever has it reads the page. It is different for each link.
- The link shows a copy made when it was created. Later changes to the workspace do not appear. The page names neither the owner nor the workspace, unless the title or the content does.
- A shared conversation holds the messages of the user and the answers of the agent since the last `/reset`. It leaves out tool calls and their results, but an answer may quote them. For a `/command`, it shows what the user typed, not what the command expanded to.
- A conversation that read an object kept to some models cannot be shared. If an object it read is restricted or deleted later, the link closes. The user sees a warning before sharing a file of such a workspace, because the server cannot tell where the content of a file comes from.
- A link lasts `share_days` at most, 30 by default. A shorter limit set later does not shorten existing links.
- A link closes when its owner revokes it in "Mes partages", when an administrator revokes it in `/admin/shares`, when its workspace is deleted, when its owner is blocked, or when the policies no longer allow it. In the last two cases it opens again if the right comes back before it expires.
- One copy holds 16 MiB at most. One user keeps 50 links and 100 MiB at most. The copies are in the database, and so are the addresses of the links, in clear: whoever reads the database can open the links in force.
- A shared HTML page runs its scripts without origin and without network, as in the preview.

The reverse proxy writes the addresses it serves in its access log. Whoever reads that log can open the links in force.

### Evaluation order

For a given resource, the engine decides in a fixed order.

1. A deny in the instance policy refuses (`instance_deny`).
2. Without a published policy for the role, everything is refused (`no_role`).
3. A deny in the role policy refuses (`role_deny`).
4. A resource missing from the role's allow list is refused (`role_not_allowed`).
5. A workspace template that restricts the family refuses what it does not list (`template_restricted`).
6. Otherwise, the resource is allowed.

The instance policy only denies and caps. Its allow list is not read. A refusal carries the reference of the policy that decided, for example `instance@3` or `role:analyste@7`, without showing its content.

### Shell commands

An empty allow list allows no command. `*` allows them all, except denied commands. Instance and role denies add up.

### WebAssembly modules

A script can run a WebAssembly module it holds as a file of the workspace, once the file is executable: `chmod +x tool.wasm && ./tool.wasm`. The module must be built for WASI preview 1, for example a Go program built with `GOOS=wasip1 GOARCH=wasm`, or a Rust or C one built for `wasm32-wasip1`.

This runs code nobody reviewed, so `*` does not allow it. A role gets it by naming `wasm` in the allow list of `shell_commands`, next to `*` or to the commands it lists. The policy form shows it as a box to check. A `wasm` in a deny list refuses it, in the instance policy for everyone.

A module gets its arguments, the exported variables, its standard input and the files of the workspace. It has no network and sees nothing of the machine. What it writes follows the same rules as a command: the agent cannot overwrite through a module a file it has not read, and the limits on file sizes and on the size of the workspace apply.

An administrator can also add modules to the shell as commands. A module is a directory of the [definitions directory](#definitions-directory): `modules/<name>/module.yaml` with a description, and the `.wasm` file beside it. The name of the directory is the name of the command. There are 20 modules of 32 MiB at most. The server checks that the file is a program for WASI preview 1, which may also import the four functions of `hardness_dl` that load libraries, and refuses a name the shell already uses. It only stores the module. The browser of each user runs it, with the same isolation as a module of the workspace. A new module arrives disabled: enable it under **Modules du shell** in the administration.

A module of the catalogue is a command like `grep`. A policy allows or denies it by its name in `shell_commands`, and `*` covers it, because an administrator chose it. `help` lists it, and the agent is told of it. The shell knows the names of the modules a user may run from the start, and the page fetches the code of one the first time a script runs it: a long catalogue costs nothing until it is used. A module whose code does not load fails when it runs, with the reason on its standard error, and the script goes on; the next run tries again. Installing, disabling and deleting a module are written to the audit log, and reach the open pages at their next load.

The browser runs the module, at the speed of compiled code. `script_timeout_ms` stops it at its next file or output operation. A module that computes without any is stopped 5 seconds after the timeout, when the page restarts the shell: the script is then lost, and the files stay as the last completed command left them.

A module learns of a refused write as an error code, and reports it in its own words. When a person changed a file since the agent read it, the agent's module fails on it with an input/output error, where a command of the shell says the file changed. The agent is told to read the file once, `cat file > /dev/null` for a binary one, and to run the command again.

#### Python, SQLite and jq

Each release of hardness carries three modules built for its shell: CPython 3.15 with its standard library, numpy and pandas, the `sqlite3` shell and jq. `misc/modules/hardness-modules.sh` downloads them at the version `go.mod` pins, checks each file against the SHA-256 the release publishes, and writes them into a directory of definitions:

```sh
misc/modules/hardness-modules.sh "$LIGHTNESS_DEFINITIONS_DIR"
```

It writes `modules/python3`, `modules/sqlite3` and `modules/jq`, each with its `module.yaml` and the licenses. They arrive disabled at the next synchronization. The page downloads the code of a module the first time a script runs it: 10.3 MB for Python, 1.7 MB for `sqlite3`, 1.3 MB for jq. The browser keeps them in its cache, under their digest.

The base of Python holds its standard library, each module compiled, and numpy 2.5 and pandas 3.1 with their C++ runtime, python-dateutil and tzdata. A release gives them as two archives; a module of lightness has one base, so the script unpacks both and packs them again into `python-base.tar.gz`, 22 MB, 87 MB unpacked. The page fetches it before the first script that names `python3`, and from then on it takes 87 MB of the memory of the shell: a session that never runs Python neither downloads nor holds it. `--no-data` leaves numpy and pandas out: the base is then `python-lib.tar.gz`, the standard library alone, 2.9 MB and 13 MB unpacked.

```sh
misc/modules/hardness-modules.sh --no-data "$LIGHTNESS_DEFINITIONS_DIR"
```

Python runs scripts and `python3 -c`, with `json`, `csv`, `re`, `datetime`, `sqlite3`, `zlib` and the rest of the standard library. It has no network, so no `pip`. In Chromium and in Firefox, a script that imports numpy and pandas and reads a CSV takes about 0.8 s. numpy has no BLAS, no threads and no SIMD, so large matrices are slow; pandas cannot map files, and nothing that needs `ctypes` works. The shell exports `PYTHONDONTWRITEBYTECODE=1`, so Python writes no compiled module into the workspace.

numpy and pandas are libraries that CPython loads with `dlopen`, through the four functions hardness gives a module for it, `hardness_dl`. A module may import them besides WASI preview 1, and nothing else. Their C++ code throws WebAssembly exceptions in the exnref format: a browser that lacks it fails on the import. Chromium and Firefox 162 have it.

The `sqlite3` shell runs on databases held as files of the workspace, saved and versioned like the others. Queries, transactions, `.import --csv` and the `-json` and `-csv` outputs work, `.system` and `.shell` do not. A database is read and written whole at each save of the workspace, so this suits databases of a few megabytes.

#### The tools of hardness

The shell also has `unzip`, `zip`, `tar`, `gzip`, `gunzip`, `zcat`, `file`, `od`, `xxd` and `base64`. They are one WASI program of hardness, `hardness-tools.wasm`, which `make wasm` builds with TinyGo at the version `go.mod` pins and the binary embeds: 1.1 MB, 0.4 MB compressed. The page fetches it from `/api/shell-tools/<sha256>` the first time a script runs one of them, once for all ten, and the browser keeps it in its cache. They are commands like `grep`: a policy allows or denies them by name in `shell_commands`, `help` lists them, and neither a module of the catalogue nor a server tool can take their names.

#### The base of a module

A module may need files of its own, such as the standard library of Python. `module.yaml` names an archive of its directory, a tar gzipped or not, and the directory where the shell unpacks it:

```yaml
description: "Python 3.15 et sa bibliothèque standard"
file: python.wasm
base:
  path: /usr/local/lib
  file: python-lib.tar.gz
```

The directory is under `/usr` or `/opt`, so it never hides a file of the workspace. The archive weighs 32 MiB at most, and 128 MiB once unpacked. The shell reads the base and cannot change it: writing to one of its files makes a copy in the workspace, and nothing of the base is saved or published. The page fetches the base before the first script that names the module, a word of the script equal to its name, and unpacks it into the running shell, which keeps it when it restarts. A script that builds the name, as `t=pyth; ${t}on3`, runs the module without its base: the page then fetches it for the next scripts, and says so on the standard error. A base that cannot be fetched stops the script before it runs, with the reason; the next script that names the module tries again.

#### The collections a module reads

A module may also read [collections](#collections) of the definitions directory, such as the configurations of amatl. `module.yaml` names their kind and the directory where the shell mounts them, one directory per key:

```yaml
description: "Documents depuis du Markdown"
file: amatl.wasm
collections:
  kind: amatl
  path: /usr/share/amatl
```

Each collection of that kind that is on, and that the policy of the user allows in the family "Collections", is mounted in `<path>/<key>`, read-only like a base. The page fetches it before the first script that names the module, as a gzipped tar the server packs from the directory and keeps until a file changes. The server looks at the files again at most every 5 seconds, so a file changed in the directory reaches the pages that load after that. A collection that does not fit a base, 32 MiB packed or 128 MiB unpacked, or that holds a file the server cannot read, is left out, and the server logs it. A collection too large is not packed again until one of its files changes; another failure is tried again at the next look. The collections of a module weigh 128 MiB unpacked together: past that, the next ones in the order of their keys are left out too. No extension is needed: the module is the reader.

#### amatl

[amatl](https://github.com/Bornholm/amatl) makes HTML documents from Markdown, with layouts, templates and resources. Its WebAssembly build has no browser, so it renders HTML and not PDF: the server tool [`render.pdf`](#printing-a-page-from-the-shell) prints the page. `misc/modules/amatl-module.sh` downloads `amatl.wasm` from a release of amatl, checks it against the SHA-256 the release publishes, and writes the module:

```sh
misc/modules/amatl-module.sh "$LIGHTNESS_DEFINITIONS_DIR" v0.33.0
# or a build of yours: make wasm in the repository of amatl
misc/modules/amatl-module.sh --file amatl.wasm "$LIGHTNESS_DEFINITIONS_DIR"
```

The module reads the collections of kind `amatl` in `/usr/share/amatl/<key>`. A configuration of amatl, a repository of layouts and resources, becomes one by its clone, or a git submodule, and a manifest beside it:

```sh
git clone https://forge.example/org/amatl-config "$LIGHTNESS_DEFINITIONS_DIR/collections/maison"
printf 'name: Maison\nkind: amatl\n' > "$LIGHTNESS_DEFINITIONS_DIR/collections/maison.yaml"
```

Synchronize, enable the module under **Modules du shell** and the collection under **Collections**, and allow `render.pdf` in `server_tools_shell`. A script then writes:

```sh
amatl render --config /usr/share/amatl/maison/booklet.yml html -o rapport.html rapport.md
render pdf --html - --wait-for body.paged-done < rapport.html > rapport.pdf
```

The layouts must hold their stylesheets, fonts and scripts, with the `resolve` function of amatl that embeds a file as a `data:` address: the page reaches no network when Gotenberg prints it. The module is 28 MB, which the page downloads the first time a script runs amatl.

### Execution limits

| Field | Default | Effect |
|---|---|---|
| `script_timeout_ms` | 10,000 | Maximum duration of a script. |
| `max_commands` | 1,000 | Number of commands per script. |
| `max_output_bytes` | 262,144 (256 KiB) | Output per stream. |
| `max_file_bytes` | 16,777,216 (16 MiB) | Size of a file. |
| `max_files` | 5,000 | Number of files in a workspace. |
| `max_workspace_bytes` | 268,435,456 (256 MiB) | Total size of a workspace. |
| `shell_tool_calls` | 20 | Calls of server tools per script. |
| `share_days` | 30 | Longest duration of a public link, in days. |

Zero means "not set here". The role replaces the defaults it sets. The instance caps the result.

### Example

An instance that denies `curl` to everyone, and an `analyste` role that uses one model, one location, the core tools and a few commands.

- The instance policy denies `curl` in `shell_commands` and sets `script_timeout_ms` to 30,000.
- The `analyste` role policy checks one model in `models` and one location in `storages`. It allows `*` in `tools`, `cat`, `grep`, `sed`, `sort`, `head` and `wc` in `shell_commands`, and `documents.render_pdf` in `server_tools_agent`.

### Workspace templates and skills

A workspace template is a directory of the [definitions directory](#definitions-directory). It provides initial files, required or optional dependencies, a suggested LLM model and restrictions. Each change of its files is a new version, and a workspace keeps the version it was created from. Restrictions are indexed by resource family (`model`, `storage`, `tool`, `shell_command`, `extension`, `server_tool_agent`, `server_tool_shell`, `template`) and can only restrict what the role grants.

A skill is a `SKILL.md` file of the same directory. The agent sees it under the ID `admin:<key>@<version>` and loads it on demand with the `load_skill` tool.

## First steps of a new user

The home page shows a new user the list "Premiers pas", with what they have left to do up to a first answer of the agent. The server ticks a step when the user does it. The list asks for a storage location first when the role offers none and allows personal ones, and for an account to link when every allowed model needs one. It goes away once complete, or when the user hides it. The help button of the home page brings it back.

The first workspace a user opens starts a tour of five stops. It does not come back on its own. The help button of the workspace opens it again.

- To offer a workspace made in one click, choose "Utiliser comme exemple" on a template in `/admin/templates`. The button appears for the roles whose policy allows the template and a storage location, when its required dependencies are there. The workspace takes the first allowed location, and the default model of the template or the first model that needs no personal account.
- "Relancer l'accueil" in `/admin/users` makes a user start over, list and tour.
- After the upgrade to the version that brings the first steps, the users who already have a workspace see neither. The help buttons work for them too.

## Definitions directory

The workspace templates, the administered skills, the modules of the shell and the collections are files of one directory of the server, which `LIGHTNESS_DEFINITIONS_DIR` names. The administration has no form to write them. The directory is meant to be the clone of a git repository: people propose a template or a skill as a change to review, and a `git pull` on the server brings it in. lightness only reads the directory. Cloning and pulling are yours to set up, with a cron job or your deployment.

```text
templates/<key>/template.yaml   name, description, default_model, dependencies, restrictions, starters
templates/<key>/files/...       the files a new workspace starts with, as text
skills/<key>/SKILL.md           a YAML front matter (name, description), then the skill
modules/<name>/module.yaml      description, and file when the directory holds several .wasm
modules/<name>/<file>.wasm      the WebAssembly module
modules/<name>/<archive>        the base of the module, when module.yaml names one
collections/<key>/...           files the extensions read, as they are
collections/<key>.yaml          name, description, kind (optional)
extensions/<id>.zip             the package of a Web extension
extensions/<id>.yaml            enabled (optional)
commands/<name>.md              a command of the conversation
```

The name of a directory is the key of the definition, the one the policies name: lower case letters, digits, `-` and `_`. Files beside the definitions, a README for one, are left alone.

```yaml
# templates/csv/template.yaml
name: Analyse CSV
description: Pour explorer des fichiers CSV.
dependencies:
  - kind: tool
    id: shell_exec
    required: true
restrictions:
  shell_command: [cat, ls, sqlite3]
starters:
  - Résume les ventes de data.csv par mois.
```

`starters` holds up to three first messages, 300 characters each. A workspace made from the template shows them while its conversation is empty. A click puts the message in the field, and the user sends it.

`restrictions` cannot name the objects of the plugins. The server refuses a template that does, and reports it.

```markdown
---
name: Charte
description: La charte de rédaction de la maison.
---

Écrire court.
```

The server applies the directory when it starts. After a pull, apply it with "Synchroniser maintenant" on the page **Définitions** of the administration, or with `lightness definitions sync`, which can run while the server does. `lightness definitions check` reads the directory and reports what is wrong without changing anything and without opening the database: run it in the continuous integration of the repository.

- Nothing is applied while one definition is wrong. The page and the command name the file and the reason. A server that starts on a wrong directory keeps what it had and logs the problems.
- A definition that is new or whose files changed is published as a new version. One that did not change is left alone.
- A new definition arrives turned off. An administrator turns it on, on the page of its family. A template that is on is offered to the roles whose policy allows it. A skill that is on is offered to the agent in every workspace. A module that is on is a command for the roles whose policy allows its name.
- An extension arrives waiting for an administrator to approve its capabilities, unless its manifest says `enabled: true`.
- A definition that leaves the directory is removed. The workspaces created from a template keep their files.

### Extensions

A [Web extension](extensions.md) is installed from its package, `extensions/<id>.zip`. The name of the file is the identifier the package declares. The directory cannot hold an extension the server ships with.

```yaml
# extensions/design.yaml
enabled: true
```

Without this file, the extension waits on `/admin/extensions` for an administrator to approve its capabilities. With `enabled: true`, the server approves them when the extension arrives, and again when a new version asks for more: whoever maintains the directory vouches for the package. Setting it later approves an extension that was waiting. Removing it turns nothing off.

An extension an administrator disabled stays disabled, whatever the directory says and whatever a new version asks for. Removing its package from the directory deletes the extension and this decision with it: a package that comes back is a new extension. The policy of each role still decides who uses an extension, family `extensions`.

An extension of the directory is replaced and removed there. The form of `/admin/extensions` still installs the others. `lightness definitions export` does not write the extensions: keep their packages.

### Commands

A command is a text the user sends by typing its name after `/` in the conversation: `/review rapport.md`. The agent receives the text of the file, with the arguments in place of `$ARGUMENTS`, or after the text when it has no such place. The conversation shows what was typed, and the text sent on demand.

```markdown
---
description: Relit un fichier et liste les fautes.
argument-hint: <fichier>
---

Relis $ARGUMENTS. Liste les fautes d'orthographe et de grammaire, ligne par ligne, sans corriger le fichier.
```

The front matter is optional. Without `description`, the first line of the text stands for it. A file holds 16 KiB at most. The name of the file is the name of the command: lower case letters, digits, `-` and `_`, starting with a letter. `help`, `compact` and `reset` are the commands of the server, and a directory that names one of them is refused.

A command arrives turned off. Turn it on, on `/admin/commands`, and it is offered in every workspace. A workspace can hold its own commands in the same form, `commands/<name>.md` among its files: they come first, and a command of the workspace hides the one of the directory with the same name.

### Collections

A collection is a tree of files for the [extensions](extensions.md#collections): design systems, document models, reference data. Its directory is served as it is, so it can be the clone of another repository, or a git submodule. The optional manifest sits beside the directory, not in it:

```yaml
# collections/opendesign.yaml
name: OpenDesign
description: Design plugins and design systems.
kind: design
```

`kind` is a label by which an extension recognizes the collections meant for it, written like a key. A collection differs from the other definitions on one point. The server does not copy it into the database: it reads the files from the directory when an extension asks. A file changed in the directory is changed at once for a collection that is on, without a synchronization. A synchronization only records a new collection, turned off, and forgets one that left. The server lists 50,000 files a collection and reads files of 4 MiB at most. It follows no link and hides `.git`.

A collection that is on is read by the extensions that have the `collections.read` capability, for the roles whose policy allows it in the family "Collections". A module of the shell that reads the collections of its kind finds each one the user may read in its directory: see [the collections a module reads](#the-collections-a-module-reads).

What an instance held before, made in the forms of an earlier version, stays in use and is marked "Hors dossier". It can only be removed. `lightness definitions export -o DIR` writes the templates, the skills and the modules of the database as a directory, to start the repository from them. A definition of the directory with the same key takes over the old one, still on.

## Rendering pages

lightness has no browser of its own. To take a screenshot of a page or print it to PDF, the server calls [Gotenberg](https://gotenberg.dev), run as a separate service. Its Chromium loads the page from lightness, by an address of the preview, `<LIGHTNESS_RENDER_CALLBACK_URL>/preview/<token>/<path>`. The server issues the token for this one rendering, bound to the person, the workspace and the `render` capability. It revokes the token when the rendering ends, and the token expires 30 seconds after the rendering's timeout anyway. The page gets the policy of every preview: its scripts run, but reach no network.

The server renders HTML pages and SVG pictures of the latest published revision. The application publishes the pending changes first. A screenshot is a PNG of a window of 1,280×800 CSS pixels by default, 4,096 pixels a side at most, or of the whole page. A PDF follows the page's CSS `@page` size, A4 when the page has none, or a paper size (A3, A4, A5, Letter, Legal), portrait or landscape. At most 4 renderings run at once on the instance, and 2 per person: a third is refused with 429 `render_busy`. `LIGHTNESS_RENDER_TIMEOUT` bounds the wait for a slot and the rendering together. A rendering gives 16 MiB at most. The tab waits 3 minutes for a tool of an extension that renders: keep the timeout under that.

The token of a rendering serves every published file of the workspace while it lives, because the page loads its stylesheets, pictures and scripts with it. Only Gotenberg gets it: the extension that asked never sees it.

Run Gotenberg on a network it shares with lightness, and keep it off the public network: it has no authentication. Its Chromium must reach the callback address and nothing else. The allow list names the preview of lightness, and Gotenberg refuses every other private address. Every flag of Gotenberg has an environment variable:

```sh
docker run -d --name gotenberg --network lightness \
  -e CHROMIUM_ALLOW_LIST='^http://lightness:3000/preview/' \
  -e CHROMIUM_DENY_PRIVATE_IPS=true -e WEBHOOK_DENY_PRIVATE_IPS=true -e PDF_DENY_PRIVATE_IPS=true \
  -e API_DISABLE_DOWNLOAD_FROM=true -e API_TIMEOUT=90s \
  gotenberg/gotenberg:9
```

Then set `LIGHTNESS_RENDER_URL=http://gotenberg:3000` and `LIGHTNESS_RENDER_CALLBACK_URL=http://lightness:3000` on lightness. Without `LIGHTNESS_RENDER_URL`, a rendering answers 503 `render_unavailable`, and the tools that need it say so.

### Printing a page from the shell

Once Gotenberg is configured, the instance has a server tool of its own, `render.pdf`, listed under **Outils serveur**. It prints a page the caller hands over, such as the HTML amatl made, and returns the PDF. A policy allows it by name, in `server_tools_shell` for the command `render pdf` of the shell, and in `server_tools_agent` for the agent. It needs no extension.

```sh
render pdf --html - --paper A4 --wait-for body.paged-done < page.html > page.pdf
```

The page goes to Gotenberg by an address of the preview that serves this page alone, as `index.html`, and that the server revokes when the rendering ends. It gets the policy of every preview, so it reaches no network: a stylesheet, a font or a picture must be in the page, as a `data:` address. `--wait-for` takes a CSS selector, and Gotenberg prints once an element matches it: a page laid out by a script, as paged.js does, says so that way. The page weighs 4 MiB at most, the standard input a command of the shell hands over. It counts among the renderings of the person and of the instance, under the same timeout. No plugin or MCP server may take the namespace `render`.

## Where data goes

Five destinations receive user data, and only these five.

- The workspace's storage location receives the saved files. For a personal location, it is the service the user chose.
- The LLM provider receives the conversation context, including the content of files the agent has read or that tools have returned. A provider with a session header also receives a digest that tells its workspaces apart.
- A server plugin receives the arguments of its call, the settings the policies give the caller and an opaque turn ID. It receives no token, no user ID and no storage path. A plugin with network access, such as `web-search`, sends to the sites it reads what its arguments hold: a query to the SearXNG instance, which forwards it to search engines, and the address of each page it reads.
- A remote MCP server receives the arguments of its calls and the headers its declaration sets. In the personal modes it also receives the key or the OAuth access token of the user the call is for, and never the one of another user. The page `/admin/mcp` and the page "Mes connexions" list what each server receives. See [mcp.md](mcp.md).
- Whoever holds a public link receives the copy it opens, once a user with the right made it. See [Public links](#public-links).

Google receives the requests that list and read the Drive of a user who linked their account, with the token of that user. It receives a content only for a workspace the user keeps there.

The application database keeps the conversation, the metadata and the copies of the public links.

## HTTP security

Every response carries these headers.

```
Content-Security-Policy: default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; connect-src 'self'; frame-src 'self'; worker-src 'self' blob:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'
X-Content-Type-Options: nosniff
Referrer-Policy: no-referrer
Cross-Origin-Opener-Policy: same-origin
Permissions-Policy: camera=(), microphone=(), geolocation=(), payment=(), usb=()
```

When `LIGHTNESS_HTTP_BASE_URL` starts with `https://`, the server adds `Strict-Transport-Security: max-age=31536000`.

Web extension files get their own, stricter policy (see [extensions.md](extensions.md)).

The session is an opaque `lightness_session` cookie, `HttpOnly`, `SameSite=Lax`, and `Secure` when the base URL uses HTTPS. The database stores only a hash of the cookie. Every write request requires the session's CSRF token. A request that the browser flags as coming from another site (`Sec-Fetch-Site`) is rejected. The admin pages answer 404 to anyone who is not an administrator.

## Audit log

The audit log is in the database, table `audit_entries`. The `/admin/audit` page shows it 50 entries at a time, the latest first. You can search the actor (their identifier, name or address), the target, the action and the correlation ID, narrow it to a period (24 hours, 7 days by default, 30 days, or everything) and to one action. The chips « Refusées », « Erreurs » and « Administration » keep the refusals, the failed operations and the configuration changes, each with its count. The detail of an entry opens beside the list, with the entries of the same correlation ID. An entry gives the actor, the workspace, the action, the target, the decision, the status, the date and the duration. It holds no token, no secret and no business content.

The following actions are recorded.

- Denied sign-ins (`auth.sign_in`, decision `denied`), with the identity provider and the reason for the denial, without the email address.
- Server tool calls of the shell (`tool.shell`), with the tool, the decision and the correlation ID.
- Remote MCP servers (`mcp.server.save`, `mcp.server.toggle`, `mcp.server.delete`, `mcp.server.refresh`, `mcp.tool.approve`, `mcp.tool.suspend`). The entry holds no header value and no secret.
- Personal MCP credentials (`mcp.credential.save`, `mcp.credential.delete`, `mcp.credential.test`, `mcp.credential.link`, `mcp.credential.unlink`), with the server as target. The entry holds neither the key nor a token.
- Server tool calls (`tool.invoke`), with the decision `allowed`, `refused`, `confirmation_required`, `confirmed` or `declined`. A call that reached its plugin carries the correlation ID the plugin received, which the supervisor writes to its logs.
- Takeover of a workspace's write lease by another tab (`workspace.lease.takeover`).
- Affiliation and policy publications (`affiliation.publish`, `policy.publish`), a discarded policy draft (`policy.discard`) and a version restored into the draft (`policy.restore`).
- Role creation and deletion (`role.save`, `role.delete`).
- LLM catalog changes (`llm.provider.save`, `llm.provider.delete`, `llm.model.save`, `llm.model.toggle`, `llm.model.vision`, `llm.model.delete`).
- Storage locations (`storage.save`, `storage.delete`, `storage.diagnose`, `workspace.cleanup`).
- Read-only locations (`read_location.save`, `read_location.delete`, `read_location.diagnose`).
- Personal read-only locations (`read_location.personal.save`, `read_location.personal.delete`, `read_location.personal.diagnose`) and personal objects (`plugin_object.personal.save`, `plugin_object.personal.delete`, `plugin_object.personal.confirm`, `plugin_object.personal.sync`), with their ID as target.
- Google Drive: the client of the instance (`google.client.save`, `google.client.delete`) and the account of a user (`google.link`, `google.unlink`). The entry holds no Google address.
- Personal storage locations (`storage.personal.save` for a creation, a change or a toggle, `storage.personal.delete`, `storage.personal.diagnose`). The target is the location ID. The entry holds no setting and no secret.
- Workspace templates and skills (`template.publish`, `template.delete`, `skill.publish`, `skill.delete`).
- Public links (`share.create`, `share.revoke`), with the kind and the ID of the link as target, never its address nor its title.
- Extensions (`extension.install`, `extension.approve`, `extension.disable`, `extension.delete`, `extension.priority`).

« Exporter en CSV » downloads the entries the filters select, at most 10,000, with the address of each actor. A target that starts like a spreadsheet formula gets a leading `'`. There is no automatic retention.

The log does not keep the rule that refused an operation. The detail of a refusal links to the policies, where the role of the person holds it.

## Reverse proxy

lightness expects a reverse proxy that terminates TLS. A few points matter.

- `LIGHTNESS_HTTP_BASE_URL` must be the public URL, the one browsers see. The server does not read `X-Forwarded-*`.
- Model responses arrive as an SSE stream (`text/event-stream`). The server sends `X-Accel-Buffering: no`, which nginx honors. Any other proxy must not buffer these responses.
- Request bodies must be allowed up to the maximum file size (`max_file_bytes`, 16 MiB by default) and up to the size of the extension upload form (9 MiB at most, for an 8 MiB package).
- The server sets no read or write timeout, because an agent turn can keep a response open for several minutes. The proxy must tolerate these durations.

Here is an example for nginx.

```nginx
server {
    listen 443 ssl;
    server_name lightness.exemple.fr;

    ssl_certificate     /etc/ssl/lightness/fullchain.pem;
    ssl_certificate_key /etc/ssl/lightness/privkey.pem;

    client_max_body_size 32m;

    location / {
        proxy_pass http://127.0.0.1:3000;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_read_timeout 600s;
    }
}
```

To listen only locally, set `LIGHTNESS_HTTP_ADDRESS=127.0.0.1:3000`.

## systemd service

An example unit, with an environment file readable by root only.

```ini
[Unit]
Description=lightness
After=network-online.target
Wants=network-online.target

[Service]
User=lightness
Group=lightness
WorkingDirectory=/var/lib/lightness
EnvironmentFile=/etc/lightness/lightness.env
Environment=TMPDIR=/tmp
ExecStart=/usr/local/bin/lightness serve
Restart=on-failure

[Install]
WantedBy=multi-user.target
```

`TMPDIR` must stay short if you deploy server plugins. Plugins also need user namespaces and Landlock. Do not add unit options that take them away from the service, such as `RestrictNamespaces=` or a too narrow `SystemCallFilter=` filter. The prerequisites are in [plugins.md](plugins.md).

## Upgrading

1. Take a backup with the binary in place (see [backup.md](backup.md)).
2. Stop the service.
3. Replace the binary, and the plugin binaries if needed, with their hashes in the descriptors.
4. Start the service. The schema updates when the database opens.
5. Check `/healthz`, then run `lightness verify`.

An archive restores only into an instance with the same schema version. Keep the old binary as long as you might need to restore an archive from before the upgrade.

The maintenance commands also migrate the database they open. So run `backup` and `verify` with the binary that serves the instance, not with a newer version.

### Knowledge bases, removed in 0.20

Version 0.20 removes the knowledge bases. For an agent that searches documents, use the plugin `library` (see [plugins.md](plugins.md#the-library-plugin)), or declare a remote MCP server that indexes them, such as amoxtli-mcp, and let the roles call its search tool in the server tools families of their policies (see [mcp.md](mcp.md)).

The upgrade deletes nothing. These leftovers stay until you remove them:

- the tables `knowledge_bases`, `knowledge_sources`, `knowledge_documents` and `knowledge_tasks`, and the column `knowledge_bases` of `workspaces`;
- the files deposited in the administered bases, under `kb/` on their storage location, and those of the personal bases, on the location of their owner;
- the index, in the directory `LIGHTNESS_KNOWLEDGE_DIR` pointed to, `/data/knowledge` in the image. The variable has no effect any more.

A forced `restore` empties these tables too. A workspace template in the definitions directory that still restricts the `knowledge` family, or depends on a base, loads without it, and `definitions export` leaves the family out. A template already published with such a dependency creates its workspaces as if it had none.

Take the files you want to keep out of `kb/` before deleting it. Lightness never writes there again, and a workspace folder still cannot be named `kb`.

The backup schema version goes from 7 to 8: an archive from 0.19 restores only with a 0.19 binary.

### Objects of the plugins, added after 0.27

The backup schema version goes from 8 to 9: an archive from 0.27 restores only with a 0.27 binary. Take a new backup once the upgrade is done.

The image now carries the plugin `library`. If `LIGHTNESS_PLUGINS_DIR` points to `/etc/lightness/plugins`, it starts with the others and keeps its index in `/data/library`. It indexes nothing until someone makes a collection, and no role reads one until its policy allows it. To search by meaning, mount an embeddings model on `/models/embeddings`.

### Objects kept to some models, added after 0.33.2

The backup schema version goes from 9 to 10: an archive from before restores only with a binary from before. Take a new backup once the upgrade is done. Nothing is restricted until an administrator says so.

### Public links, added after 0.35

No role can share until its policy allows it. The backup schema version stays at 10. A backup leaves the public links out, so that a restore does not open again a link revoked since.

### Google Drive, added after 0.36

Nothing changes until an administrator declares a client. The backup schema version stays at 10.
