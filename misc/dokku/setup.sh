#!/bin/sh
# Prepares a Dokku application for lightness, with sign-in through GitHub.
# Run it as root on the Dokku host: the storage directory must belong to
# uid 10001, the user of the image.
#
#   APP=lightness DOMAIN=lightness.example.org \
#   GITHUB_CLIENT_ID=... GITHUB_CLIENT_SECRET=... \
#   ADMIN_EMAIL=admin@example.org sh setup.sh
#
# The script can be run again: it keeps the encryption key it generated.
set -eu

APP=${APP:-lightness}
DOMAIN=${DOMAIN:?set DOMAIN}
STORAGE=${STORAGE:-/var/lib/dokku/data/storage/$APP}
WORKSPACES=${WORKSPACES:-/var/lib/dokku/data/storage/$APP-workspaces}
# The clone of the repository of definitions: templates, skills, modules.
DEFINITIONS=${DEFINITIONS:-/var/lib/dokku/data/storage/$APP-definitions}
IMAGE=${IMAGE:-ghcr.io/bornholm/lightness}

dokku apps:exists "$APP" 2>/dev/null || dokku apps:create "$APP"

# The database in /data, and a directory of its own for the files of the
# workspaces: the root to give a local storage location.
dokku storage:ensure-directory --chown false "$APP"
mkdir -p "$STORAGE" "$WORKSPACES" "$DEFINITIONS" && chown 10001:10001 "$STORAGE" "$WORKSPACES" && chmod 750 "$WORKSPACES"
if ! dokku storage:list "$APP" | grep -q "$STORAGE:/data"; then
	dokku storage:mount "$APP" "$STORAGE:/data"
fi
if ! dokku storage:list "$APP" | grep -q "$WORKSPACES:/workspaces"; then
	dokku storage:mount "$APP" "$WORKSPACES:/workspaces"
fi
# The application only reads the definitions.
if ! dokku storage:list "$APP" | grep -q "$DEFINITIONS:/definitions"; then
	dokku storage:mount "$APP" "$DEFINITIONS:/definitions:ro"
fi

# One instance, and never two at once: the previous container stops before
# the next one starts, at the price of a few seconds without service. Leases
# and caches live in the memory of the process.
dokku ps:scale --skip-deploy "$APP" web=1
dokku checks:disable "$APP" web

dokku domains:set "$APP" "$DOMAIN"
dokku ports:set "$APP" http:80:3000
# nginx refuses a body over 1 MiB by default, and answers 413 to the upload
# of a larger file. The server bounds a file itself, 16 MiB by default.
dokku nginx:set "$APP" client-max-body-size 32m

# The key that encrypts what users entrust to the instance: LLM tokens,
# secrets of personal storage locations, credentials of MCP servers.
# Generated once: a new one would make all of them unreadable.
if [ -z "$(dokku config:get "$APP" LIGHTNESS_TOKEN_ENCRYPTION_KEY || true)" ]; then
	dokku config:set --no-restart "$APP" LIGHTNESS_TOKEN_ENCRYPTION_KEY="$(openssl rand -hex 32)"
fi

# Secrets are read from variables of the application, by reference.
dokku config:set --no-restart "$APP" \
	LIGHTNESS_HTTP_BASE_URL="https://$DOMAIN" \
	LIGHTNESS_DEFINITIONS_DIR=/definitions \
	LIGHTNESS_TOKEN_ENCRYPTION_KEY_REF=env:LIGHTNESS_TOKEN_ENCRYPTION_KEY \
	LIGHTNESS_BOOTSTRAP_ADMINS="${ADMIN_EMAIL:?set ADMIN_EMAIL (the primary, verified address of the GitHub account)}" \
	LIGHTNESS_IDPS=github \
	LIGHTNESS_IDP_GITHUB_TYPE=github \
	LIGHTNESS_IDP_GITHUB_LABEL="${GITHUB_LABEL:-GitHub}" \
	LIGHTNESS_IDP_GITHUB_CLIENT_ID="${GITHUB_CLIENT_ID:?set GITHUB_CLIENT_ID}" \
	LIGHTNESS_GITHUB_CLIENT_SECRET="${GITHUB_CLIENT_SECRET:?set GITHUB_CLIENT_SECRET}" \
	LIGHTNESS_IDP_GITHUB_CLIENT_SECRET_REF=env:LIGHTNESS_GITHUB_CLIENT_SECRET

echo "Application $APP is ready. Deploy a released version:"
echo "  dokku git:from-image $APP $IMAGE:<version>"
echo "Then turn TLS on, once the DNS of $DOMAIN points here:"
echo "  dokku letsencrypt:set $APP email <address> && dokku letsencrypt:enable $APP"
echo "Root of a local storage location, in the administration: /workspaces"
echo "Callback URL to register in the GitHub OAuth App:"
echo "  https://$DOMAIN/auth/github/callback"
