# @lightness/extension-sdk

Le SDK public des extensions Web de lightness. Une extension s'exécute dans un cadre isolé (`<iframe sandbox="allow-scripts">`, sans `allow-same-origin`) : origine opaque, aucun cookie, aucun accès au document de l'application, aucun réseau. Tout ce qu'elle fait passe par des messages que l'hôte vérifie. Ce module enveloppe ce protocole.

Construction : `npm install && npm run build` (ou `make sdk-extension` à la racine du dépôt) produit `dist/index.js`, un module ESM sans dépendance, et ses types. Une extension l'embarque dans son paquet, par exemple sous le nom `lightness-sdk.js`.

## Paquet

Une archive zip avec `manifest.json` à la racine, la page d'entrée et ses fichiers :

```json
{
  "id": "qcm",
  "name": "QCM",
  "version": "1.0.0",
  "sdk": "1",
  "entry": "index.html",
  "capabilities": ["interactions"],
  "contributions": {
    "tools": [
      {
        "name": "ask",
        "kind": "interaction",
        "blocking": true,
        "description": "…",
        "parameters": { "type": "object", "properties": { "choices": { "type": "array" } } },
        "response_schema": { "type": "object", "properties": { "selected": { "items": { "enum": { "$args": "/choices/*/id" } } } } }
      }
    ]
  }
}
```

- `id` : 2 à 32 caractères, minuscules et chiffres. Le modèle voit les outils sous le nom `<id>_<outil>`.
- `tools[].kind` : `local` (l'outil s'exécute dans le cadre de l'extension, capacité `tools`) ou `interaction` (une demande affichée dans la conversation, capacité `interactions`). Une interaction `blocking` fait attendre le tour et doit dire quel schéma la réponse respecte : `response_schema`, où `{"$args": "/chemin/*/x"}` est remplacé par les valeurs trouvées dans les arguments de l'appel, ou `response_schema_from`, le chemin d'un argument qui contient lui-même le schéma.
- `panels`, `menus`, `actions` : `{ id, title, slot?, exclusive? }`. Emplacements de panneau : `files` et `terminal` (ceux du noyau, qu'un panneau `exclusive` remplace), `side` (emplacement libre, valeur par défaut). Un emplacement exclusif demandé par plusieurs extensions va à la priorité la plus haute, réglée dans l'administration.
- `renderers` : `[{ "tool": "write_file" }]` ou `[{ "role": "assistant" }]`, pour afficher autrement un résultat d'outil ou un message.
- `compaction: true` : l'extension résume la partie ancienne de la conversation.
- `viewers` : `[{ "id": "pdf", "title": "PDF", "suffixes": [".pdf"] }]`, capacité `viewers`. L'éditeur ouvre dans le cadre de l'extension les fichiers dont le nom finit par l'un des suffixes, sans tenir compte de la casse. Un suffixe s'écrit en minuscules et commence par un point. Si plusieurs extensions déclarent le même suffixe, la priorité la plus haute l'emporte.
- `instructions` : un texte de 4 000 caractères au plus, ajouté aux instructions de l'agent après `AGENTS.md`. Capacité `context`.
- `context_files` : jusqu'à 4 chemins relatifs du workspace, comme `["MEMORY.md"]`. Le serveur ajoute le contenu publié de chacun aux instructions de l'agent, 16 Kio au plus par fichier. Un fichier absent est ignoré. Capacité `context`. Ces textes guident l'agent sans lui donner de droit.

Le serveur sert les fichiers avec une CSP qui interdit tout réseau et tout script en ligne : chaque script est un fichier, chargé par `<script type="module" src="…">`. Pas de CDN, pas de police distante.

L'administrateur installe le paquet (`/admin/extensions`), approuve ses capacités, puis la politique d'un rôle l'autorise (`extensions.allow`). Une version qui demande une capacité nouvelle repasse par l'approbation.

## Capacités

| Capacité | Ce qu'elle permet |
| --- | --- |
| `interactions` | rendre et clore les demandes de ses outils `interaction` |
| `tools` | traiter ses outils `local` |
| `compaction` | proposer un résumé de la conversation |
| `panels`, `menus`, `actions` | ses panneaux, entrées de menu, actions de la barre |
| `renderers` | ses rendus de résultats d'outils et de messages |
| `files.read` | lire et lister les fichiers du workspace |
| `files.write` | écrire un fichier, avec l'origine `plugin` : un fichier existant doit avoir été lu par l'agent dans sa version actuelle |
| `conversation.read` | lire les messages de la conversation |
| `viewers` | ses afficheurs de fichiers dans l'éditeur |
| `preview` | obtenir l'adresse d'aperçu d'un fichier publié avec `files.preview` |
| `context` | ses `instructions` et ses `context_files` dans les instructions de l'agent |

Un appel dont la capacité n'a pas été approuvée est refusé avec le code `capability_denied`.

## API

```js
import { connect } from "./lightness-sdk.js";

const lightness = await connect();
lightness.context.mode; // "background" | "interaction" | "panel" | "renderer" | "viewer"

// Une demande de la conversation. render est rappelée à chaque changement
// (réponse acceptée, annulation, réponse refusée) : elle redessine tout.
lightness.onInteraction("ask", (interaction, view) => {
  // interaction.request, interaction.status, interaction.response, view.error
});
await lightness.answer({ selected: ["pdf"] }); // rejette avec le code invalid_response si le serveur refuse
await lightness.cancel();

lightness.registerTool("count", async (args) => ({ content: "3" }));
lightness.onCompaction(async (request) => "résumé…");
lightness.panel("notes", (panel) => { /* dessine le panneau */ });
lightness.renderer("write_file", (data) => { /* data.call, data.result */ });
lightness.onAction("export", async () => ({ notice: "Exporté." }));
lightness.onMenu("aide", () => {});
// Un afficheur. render est appelée à l'ouverture du fichier, puis à chaque
// événement file, quand le fichier change ou qu'une révision est publiée.
lightness.viewer("pdf", async (file) => {
  const bytes = await lightness.files.readBytes(file.path); // Uint8Array, 16 Mio au plus
});

await lightness.files.read("notes.md");
await lightness.files.list("docs");
await lightness.files.write("notes.md", "…");
await lightness.files.preview("site/index.html"); // "/preview/<jeton>/site/index.html"
lightness.files.onChange(() => { /* un panneau relit ses fichiers après chaque publication */ });
await lightness.conversation.read();

lightness.resize(); // la hauteur du cadre suit aussi le document tout seul
```

Le même fichier d'entrée sert tous les cadres de l'extension : un cadre caché d'arrière-plan (outils, compaction, menus, actions) et un cadre par chose affichée (chaque demande, chaque panneau, chaque rendu). Enregistrez tous les gestionnaires dès le chargement ; le SDK n'appelle que ceux qui concernent le cadre.

Un cadre affiché doit avoir rendu son contenu dans les 5 secondes, sinon le noyau affiche la demande lui-même (rendu de secours) et propose de l'annuler. Un afficheur qui manque ce délai laisse l'éditeur afficher le fichier comme sans extension.

Un afficheur remplit la zone de l'éditeur. Il ne demande pas de hauteur, et le SDK n'en envoie pas en mode `viewer`.

`files.preview` rend une adresse relative à la racine de l'instance, sous laquelle le serveur sert la dernière révision publiée du workspace. Ouvrez-la dans un `<iframe sandbox="allow-scripts">`, où la page tourne sans origine, sans réseau et sans formulaire. Elle ne montre pas les modifications que l'onglet n'a pas encore publiées. Rechargez-la à l'événement `file`. Le cadre de l'extension ne peut afficher que des adresses de l'instance (`frame-src 'self'`).

Le cadre n'a pas `allow-forms` : l'événement `submit` d'un formulaire n'arrive jamais. Gardez `<form>` pour la sémantique et réagissez au clic du bouton et à Entrée.

## Protocole (version 1)

Messages `postMessage` de la forme `{ "lightness": 1, "type": …, … }`, entre le cadre et la fenêtre parente. L'hôte n'écoute que les cadres qu'il a créés (`event.source`) et d'origine opaque (`"null"`).

| Sens | Type | Contenu |
| --- | --- | --- |
| cadre vers hôte | `hello` | `{ sdk }` ; l'hôte répond `welcome` |
| hôte vers cadre | `welcome` | `{ context: { extension, version, sdk, capabilities, mode, interaction?, panel?, renderer?, viewer? } }`, où `viewer` vaut `{ id, title, path }` |
| cadre vers hôte | `request` | `{ id, method, params }` : `files.read`, `files.list`, `files.write`, `files.readBytes` (rend du base64), `files.preview`, `conversation.read`, `interaction.answer`, `interaction.cancel` |
| hôte vers cadre | `response` | `{ id, ok, result }` ou `{ id, ok: false, error: { code, message } }` |
| hôte vers cadre | `call` | `{ id, method, params }` : `tool { name, arguments }`, `compaction { request }`, `action { id }`, `menu { id }` |
| cadre vers hôte | `result` | `{ id, ok, result }` ou `{ id, ok: false, error }` |
| hôte vers cadre | `event` | `{ name: "interaction", data }` quand la demande change |
| hôte vers cadre | `event` | `{ name: "theme", data }` quand le thème change : `"light"` ou `"dark"` |
| hôte vers cadre | `event` | `{ name: "file", data: { path } }` quand le fichier d'un afficheur change ou qu'une révision est publiée |
| hôte vers cadre | `event` | `{ name: "files" }` quand une révision est publiée, pour les panneaux d'une extension qui a `files.read` |
| cadre vers hôte | `ready` | le contenu est rendu |
| cadre vers hôte | `resize` | `{ height }`, bornée par l'hôte entre 32 et 1200 pixels, ignorée pour un afficheur |

Un cadre de demande ne peut répondre qu'à la demande qu'il affiche, et seulement tant qu'elle attend.
