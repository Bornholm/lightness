# lightness

lightness est un espace de travail conversationnel auto-hébergé. Chaque personne ouvre des workspaces où un agent LLM lit et écrit des fichiers, exécute des scripts dans un shell isolé et appelle des outils. Le shell et le système de fichiers tournent dans le navigateur, dans un module WebAssembly. Le serveur Go garde la conversation, les révisions des fichiers, les droits et le relais vers les fournisseurs de modèles.

Le serveur fournit aussi les éléments suivants.

- la connexion par OIDC ou OAuth2 (Gitea, GitLab, Google, GitHub, Keycloak...) ;
- des affiliations par email ou domaine, des rôles et des politiques versionnées ;
- trois connecteurs de stockage (`local-server`, `s3`, `webdav`) ;
- des extensions Web, exécutées dans des cadres isolés ;
- des plugins serveur, binaires Go lancés dans une isolation Linux.

## État du projet

La V1 est en cours de développement. Les phases 0 à 4 du plan (`PLAN.md`) sont livrées, la phase 5 (préproduction) est en cours. Aucune version n'est publiée et le dépôt n'a pas de tag. Les limites connues sont décrites dans chaque document de `docs/`.

Licence AGPL-3.0-or-later (voir `LICENSE`). Les SDK des plugins et des extensions sont dans ce dépôt, sous la même licence.

## Prérequis de build

- Go 1.27.4 ou plus récent (directive `go` de `go.mod`).
- Node.js et npm, pour l'application workspace, le SDK des extensions et les tests navigateur.
- `zip`, pour empaqueter les extensions (`make extensions`), et `sha256sum`, pour les plugins (`make plugins`).
- Un accès réseau au premier build. `make generate` installe `templ` dans `tools/templ/bin`, et `make web` lance `npm ci`.
- `protoc`, seulement pour régénérer le code du contrat des plugins (`make proto`). Ce code est commité dans `sdk/plugin/pluginv1`.

## Démarrage rapide

Construire le binaire. Il embarque l'application workspace et le module WebAssembly.

```sh
make build
```

Le binaire est `bin/lightness`. La configuration passe par des variables d'environnement préfixées `LIGHTNESS_`. Voici le minimum pour une instance accessible en HTTPS derrière un proxy, avec une forge Gitea comme fournisseur d'identité.

```sh
export LIGHTNESS_HTTP_BASE_URL=https://lightness.exemple.fr
export LIGHTNESS_IDPS=forge
export LIGHTNESS_IDP_FORGE_LABEL="Forge de l'organisation"
export LIGHTNESS_IDP_FORGE_ISSUER=https://forge.exemple.fr/
export LIGHTNESS_IDP_FORGE_CLIENT_ID=identifiant-du-client
export LIGHTNESS_IDP_FORGE_CLIENT_SECRET_REF=file:/etc/lightness/forge-client-secret
export LIGHTNESS_BOOTSTRAP_ADMINS=admin@exemple.fr

bin/lightness
```

Sans autre réglage, le serveur écoute sur `:3000` et crée la base SQLite `data/lightness.sqlite` dans le répertoire courant. Le fournisseur d'identité doit connaître l'adresse de retour `https://lightness.exemple.fr/auth/forge/callback`.

Le premier administrateur se connecte avec l'adresse listée dans `LIGHTNESS_BOOTSTRAP_ADMINS`. Le fournisseur d'identité doit avoir vérifié cette adresse. L'administration est sous `/admin`. Pour qu'une autre personne puisse travailler, il faut, dans cet ordre, faire ce qui suit.

1. créer un emplacement de stockage et lancer son diagnostic (`/admin/storages`) ;
2. déclarer un fournisseur LLM et au moins un modèle (`/admin/llm`) ;
3. créer un rôle, puis publier sa politique avec les modèles, les emplacements, les outils et les commandes shell autorisés (`/admin/policies`) ;
4. publier des règles d'affiliation qui donnent ce rôle à des adresses ou à des domaines (`/admin/affiliations`).

Le rôle `admin` n'autorise lui aussi que ce que sa politique publie. Un administrateur qui veut créer des workspaces doit donc publier une politique pour le rôle `admin`. Le détail est dans [docs/exploitation.md](docs/exploitation.md).

## Image Docker et binaires publiés

Chaque tag `v*` publie, par GoReleaser, des binaires statiques pour Linux et macOS (amd64 et arm64) et l'image `ghcr.io/bornholm/lightness` pour Linux. L'image écoute sur le port 3000, tourne sans privilège et garde sa base SQLite dans le volume `/data`.

```sh
docker run -d --name lightness -p 3000:3000 -v lightness-data:/data \
  -e LIGHTNESS_HTTP_BASE_URL=https://lightness.exemple.fr \
  -e LIGHTNESS_IDPS=forge \
  -e LIGHTNESS_IDP_FORGE_ISSUER=https://forge.exemple.fr/ \
  -e LIGHTNESS_IDP_FORGE_CLIENT_ID=identifiant-du-client \
  -e LIGHTNESS_IDP_FORGE_CLIENT_SECRET_REF=file:/run/secrets/forge-client-secret \
  -e LIGHTNESS_BOOTSTRAP_ADMINS=admin@exemple.fr \
  ghcr.io/bornholm/lightness:latest
```

Un emplacement de stockage local doit pointer dans `/data` ou dans un autre volume monté. L'image ne contient aucun plugin serveur. Pour construire les mêmes artefacts sans rien publier, lancez `goreleaser release --snapshot --clean`. Ils arrivent dans `release/`.

## Serveur de développement

`internal/devserver/dev_test.go` démarre une instance complète sur des faux. Un fournisseur d'identité connecte sans rien demander, un faux modèle répond selon un script et un stockage local temporaire garde les fichiers.

```sh
make wasm web extensions plugins
TMPDIR=/tmp LIGHTNESS_DEV=1 go test ./internal/devserver -run TestServe -timeout 0 -v
```

L'adresse du serveur s'affiche au démarrage. Trois variables règlent ce serveur.

- `LIGHTNESS_DEV_USER` choisit la personne connectée. Une adresse en `@exemple.fr` est analyste, `root@exemple.fr` est administrateur. Par défaut, `alice@exemple.fr`.
- `LIGHTNESS_DEV_URL_FILE` désigne un fichier où écrire l'adresse du serveur.
- `LIGHTNESS_DEV_TEST_EXTENSIONS=1` installe aussi les extensions de `dist/test-extensions`, utilisées par les tests navigateur.

Les extensions de `dist/extensions` sont installées, approuvées et autorisées aux analystes. Le plugin `render-pdf` de `dist/plugins` est lancé s'il a été construit, isolé si l'hôte le permet, sans isolation sinon. Le faux modèle réagit à des mots-clés du message (`écris a.txt: contenu`, `lis a.txt`, `liste`, `shell: commande`, `qcm`, `formulaire`, `diagramme`, `pdf`...).

## Tests

```sh
make test       # tests Go du serveur, du SDK des plugins et des plugins
make test-web   # tests de l'application workspace (Vitest), construit d'abord le module WebAssembly
make test-e2e   # recette navigateur (Playwright) contre le serveur de développement
```

Les tests des plugins créent des sockets Unix sous `TMPDIR`. Le chemin d'une socket est limité à 107 octets, donc un `TMPDIR` long fait échouer ces tests. Gardez un `TMPDIR` court, par exemple `/tmp`.

`make test-e2e` construit le module WebAssembly, l'application, les extensions et les plugins, démarre le serveur de développement puis pilote Chromium. Si le Chromium de Playwright n'est pas installé, `PLAYWRIGHT_CHROMIUM_PATH` désigne celui du système.

```sh
TMPDIR=/tmp PLAYWRIGHT_CHROMIUM_PATH=/usr/bin/chromium make test-e2e
```

Pour viser un serveur déjà démarré à la main, donnez son adresse dans `E2E_BASE_URL`.

## Documentation

- [docs/exploitation.md](docs/exploitation.md) décrit la configuration, l'identité, la base de données, le stockage, les modèles LLM, les affiliations et les politiques, la sécurité, l'audit, le proxy inverse et la mise à jour.
- [docs/sauvegarde.md](docs/sauvegarde.md) décrit les commandes `backup`, `restore` et `verify`.
- [docs/plugins.md](docs/plugins.md) explique comment déployer un plugin serveur et en écrire un avec `sdk/plugin`.
- [docs/extensions.md](docs/extensions.md) explique comment installer et approuver une extension Web, et comment elle est isolée.
- [sdk/extension/README.md](sdk/extension/README.md) explique comment écrire une extension Web.
- `PLAN.md` donne le plan d'implémentation et les décisions prises en cours de route.
