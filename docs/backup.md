# Backup and restore

Three commands of the binary cover backup. They read the same configuration as the server, from the `LIGHTNESS_*` variables. They use only `LIGHTNESS_STORAGE_DATABASE_DSN` and the secrets of the storage locations. `verify` also uses `LIGHTNESS_TOKEN_ENCRYPTION_KEY_REF` and `LIGHTNESS_USER_STORAGE_ALLOWED_HOSTS`, to reach personal storage locations.

```
lightness backup -o FICHIER
lightness restore -i FICHIER [-force]
lightness verify [-deep]
```

`lightness <command> -h` shows the options. The exit codes are 0 on success, 1 on failure or when a problem is found, and 2 for an invalid command line.

## What an archive contains

An archive is a gzip-compressed tar stream. Its entries come in this order.

1. `header.json` gives the format (`lightness-backup`), the format version (1), the creation date, the database schema version and the list of tables.
2. `tables/<table>/<batch>.jsonl` holds the rows of each table, one JSON object per line, in batches of 500.
3. `objects/<workspace>/<sha256>` holds each file that the current revision of an active workspace references, once per workspace and per hash.

The whole database is exported, except sessions and public links. The archive therefore holds users, roles, affiliations, policies, the LLM catalog, user tokens, the audit log, storage locations, read-only locations, the objects of the plugins, workspaces with all their revisions, workspace templates, conversations, skills, interactions, extensions with their files, and MCP servers with their tools and the personal credentials of their users.

```sh
tar -xzOf sauvegarde.tar.gz header.json
```

### What is not backed up

- The `data_dir` of the plugins. A plugin builds it again from the objects and the files, with the job that runs when the server starts.
- Sessions. After a restore, everyone must sign in again.
- The readable files of the workspace folders (see [Readable and synchronised files](operations.md#readable-and-synchronised-files)), and what the server knew of them. A restore writes back the contents and the manifests in `.lightness/`. When the server starts, it writes the files of each workspace to its folder again. A file the folder still holds, on a personal location for instance, is compared with the workspace: the same content is left alone, another content comes back as a conflict copy, and nothing is removed.
- The content of old revisions, pending uploads and deleted workspaces. Their rows stay in the database, but nothing visible depends on their content.
- The secrets given by a reference. The archive holds only `env:` and `file:` references. Back up the files and variables they point to separately.
- The token encryption key (`LIGHTNESS_TOKEN_ENCRYPTION_KEY_REF`). Users' LLM tokens, the secrets of storage and read-only locations, LLM providers and MCP servers typed in a form, and the personal keys and OAuth tokens of MCP servers are exported encrypted. Without the same key, they are unreadable and every user must link their account again. `restore` opens the administered storage locations to write their files: one whose secret was typed needs the same key, and the restore fails without it.

### Personal storage locations

The files of a workspace on a personal location stay on the storage service of its owner. `backup` and `restore` never open a personal location, so they need neither its service nor its secrets.

- `backup` puts the row of the location in the archive, with its secrets still encrypted, and none of its files. It lists on the standard error the workspaces it left out. Backing up those files is up to their owner.
- `restore` loads the rows as they are. The workspaces find their files where they were, on the service of the user. With another encryption key, the owner enters the secrets of the location again.
- `verify` checks the files on the service of the user, through the network guard. It lists what it finds there in a section of its own, with the owner of each unreachable location, and these findings do not change the exit code: the operator runs neither that service nor its backups. A workspace that points at the personal location of another user is a fault of the database. `verify` reports it with the problems of the instance, does not read it, and exits with code 1.

### Personal MCP credentials

The table `mcp_credentials` holds, for each user and each MCP server in a personal mode, the key or the OAuth tokens, sealed under the token encryption key. `backup` copies the rows as they are, still sealed, and `restore` loads them as they are. Neither command opens them nor contacts an MCP server. After a restore with another key, a call with such a credential fails with `reauth_required`, and the user saves a new key or links the account again.

The Google accounts that users linked for their Drive are in the same table, under the server `@google-drive`. The same rules apply. A workspace a user keeps in their Drive is on a personal location: see [Personal storage locations](#personal-storage-locations).

The archive holds the files and conversations of all users. `backup` creates it readable by its owner only. Store it as sensitive data.

### Schema version

The schema version identifies the shape of the rows. It changes when a data model changes in a way an older archive could not load. `restore` rejects an archive whose version differs from the binary's. So keep the binary that produced an archive as long as you might have to restore it.

Version 5 added the table `mcp_credentials` and the fields of the personal modes of MCP servers. A restore needs every table the binary knows, so an archive of version 4 cannot be loaded by a binary of version 5.

Version 7 added the folder of a workspace and the readable files of a storage location. An archive of version 6 needs the binary that made it.

Version 8, in 0.20, removed the knowledge bases: their four tables, the bases attached to a workspace, the family of the policies and the `knowledge/` directory of the archive. An archive of version 7 needs a 0.19 binary.

Version 9, after 0.27, added the read-only locations, the objects of the plugins with their state, the runs of their jobs, and what a workspace leaves out. An archive of version 8 needs a binary from 0.20 to 0.27.

## Backing up

```sh
lightness backup -o /var/backups/lightness/lightness-$(date +%Y%m%d-%H%M).tar.gz
```

The archive is first written to a temporary file in the same directory, then renamed once complete. A failed backup therefore leaves no truncated archive under the expected name. `-o -` writes to standard output, for example to encrypt on the fly.

```sh
lightness backup -o - | age -r age1exempledecleepublique > lightness.tar.gz.age
```

For each file read from a location, the size and the SHA-256 hash must match the manifest. On the first mismatch, the command fails and names the workspace and the file. An archive you cannot restore is worth no more than no archive.

The backup can run while the server is running. The tables are not read in a single snapshot, but a published revision no longer changes, so its files are still there when the export reads them. If a workspace is deleted during the export, the command fails. Run it again.

The command opens the database and updates its schema like the server does. Run it with the binary that serves the instance.

## Verifying

`verify` checks that the files referenced by the current revision of each active workspace are present in their location, with the right size. `-deep` also reads back each file and checks its hash, which costs a full read of the storage.

```sh
lightness verify -deep
```

The report goes to standard output. It lists the unreachable locations and the workspaces they prevent from being checked. Then, for each failing workspace, it lists the missing, altered or unreadable files. A section on personal storage locations follows when one of them has a finding. The report ends with "Aucun problème détecté." ("No problem found.") when all is well, with exit code 0. The code is 1 as soon as a location of the instance has a problem. A finding on a personal location alone leaves the code at 0.

Run `verify` after a restore, after an upgrade, and from time to time to detect a loss in a location.

## Restoring

### Safeguards

- `restore` refuses a database that already holds data. `-force` first empties all tables, sessions included, then loads the archive.
- The archive must come from lightness, in format version 1 and in the binary's schema version. It must declare every table the binary knows, and nothing else. A row with an unknown field is rejected rather than truncated.
- Each file is written to a temporary area of its location and hashed on the way. It becomes final only if its hash matches.
- The rows are loaded in a single transaction. It is committed only once all expected files are written and checked. A failure leaves the database in its previous state. Files already written stay in the locations, where they have no effect. A new attempt rewrites them.

### Procedure

1. Stop the server. The transaction can hold the database for the whole restore.
2. Prepare the server environment. You need the target `LIGHTNESS_STORAGE_DATABASE_DSN`, the files and variables that the locations' secret references point to and the token encryption key.
3. Check that the locations described in the archive are reachable from this host. Files are written where the restored database configures them. That means the same directory for `local-server`, the same bucket for `s3` and the same collection for `webdav`. Personal locations are not written to.
4. Run the restore.

   ```sh
   lightness restore -i /var/backups/lightness/lightness-20261212-0300.tar.gz
   ```

   On a database that already holds data, the command stops with the message "La base contient déjà des données. Relancez avec -force pour remplacer tout son contenu." ("The database already contains data. Run again with -force to replace all its content."). Run it again with `-force` if you want to replace all its content.
5. Run `lightness verify -deep`.
6. Start the server. Users sign in again.

`restore` reads a file. It does not read standard input. Decrypt an encrypted archive to a file first.

To restore on another host with another `local-server` directory, copy the directory from the archive as is or create the original path. You can change a location's configuration only once the server has started.

## Scheduling

An example script, run every night, that keeps fourteen archives and checks the storage.

```sh
#!/bin/sh
# /usr/local/sbin/lightness-backup
set -eu

set -a
. /etc/lightness/lightness.env
set +a

dir=/var/backups/lightness
mkdir -p "$dir"

/usr/local/bin/lightness backup -o "$dir/lightness-$(date +%Y%m%d-%H%M).tar.gz"
/usr/local/bin/lightness verify

ls -1t "$dir"/lightness-*.tar.gz | tail -n +15 | xargs -r rm --
```

With systemd, use a service unit and a timer.

```ini
# /etc/systemd/system/lightness-backup.service
[Unit]
Description=Sauvegarde de lightness

[Service]
Type=oneshot
User=lightness
Group=lightness
WorkingDirectory=/var/lib/lightness
ExecStart=/usr/local/sbin/lightness-backup
```

```ini
# /etc/systemd/system/lightness-backup.timer
[Unit]
Description=Sauvegarde nocturne de lightness

[Timer]
OnCalendar=*-*-* 03:00:00
Persistent=true

[Install]
WantedBy=timers.target
```

```sh
systemctl enable --now lightness-backup.timer
```

Copy the archives off the host. An archive on the same disk as the database does not protect against losing that disk. Try a full restore on a test instance regularly.
