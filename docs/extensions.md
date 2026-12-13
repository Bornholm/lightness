# Extensions Web

Une extension Web ajoute à l'application workspace des outils pour l'agent, des demandes affichées dans la conversation (un QCM, un formulaire, un diagramme), des panneaux, des entrées de menu, des actions, des rendus de messages, une stratégie de résumé de la conversation, des afficheurs de fichiers et des instructions pour l'agent. Elle tourne dans le navigateur de l'utilisateur, dans un cadre isolé, et n'agit que par une API que l'application contrôle.

Ce document s'adresse à l'administrateur. Pour écrire une extension, lisez [sdk/extension/README.md](../sdk/extension/README.md).

## Paquets

Une extension se distribue en archive zip, avec `manifest.json` à la racine, la page HTML d'entrée et ses fichiers. Les extensions de référence (`qcm`, `form`, `diagram`) et l'exemple `rating` se construisent avec le SDK.

```sh
make extensions
ls dist/extensions
```

Le serveur refuse un paquet qui ne respecte pas ces règles.

- 8 Mo au plus, compressé comme décompressé, et 256 fichiers au plus.
- Des chemins relatifs et propres, sans `..` ni `\`.
- Un manifeste lisible, sans champ inconnu.
- Un identifiant de 2 à 32 caractères, minuscules et chiffres, qui commence par une lettre.
- Une version de la forme `1.2.3`, avec un suffixe facultatif (`1.2.3-beta.1`).
- La version du SDK `"1"`, la seule que parle le serveur.
- Une page d'entrée `.html` présente dans le paquet.
- Des capacités connues, chacune déclarée une fois.
- Des afficheurs aux suffixes en minuscules qui commencent par un point, 16 au plus chacun.
- Des instructions de 4 000 caractères au plus, et 4 fichiers de contexte au plus, en chemins relatifs propres du workspace.
- Pour chaque contribution, la capacité qui la permet. Un manifeste qui contribue un outil sans demander `tools`, par exemple, est refusé plutôt que tronqué.

## Capacités

Une extension n'obtient que les capacités que l'administrateur a approuvées. L'application refuse toute requête d'une extension dont la capacité manque, et n'appelle jamais une extension pour une contribution qu'elle n'a pas le droit de fournir.

| Capacité | Ce qu'elle permet |
|---|---|
| `tools` | Proposer à l'agent des outils exécutés dans le cadre de l'extension. |
| `interactions` | Afficher des demandes dans la conversation et y répondre. |
| `compaction` | Résumer la conversation quand le contexte devient trop long. |
| `panels` | Ajouter des panneaux. |
| `menus` | Ajouter des entrées de menu. |
| `actions` | Ajouter des actions à la barre. |
| `renderers` | Personnaliser l'affichage des messages et des résultats d'outils. |
| `files.read` | Lire et lister les fichiers du workspace. |
| `files.write` | Écrire dans les fichiers du workspace. |
| `conversation.read` | Lire les messages de la conversation. |
| `viewers` | Afficher dans l'éditeur les fichiers de certains suffixes, par exemple `.pdf`. |
| `preview` | Obtenir une adresse où le serveur sert les fichiers publiés du workspace, pour un aperçu. |
| `context` | Ajouter aux instructions de l'agent un texte fixe et le contenu de fichiers du workspace. |

## Extensions livrées

Le serveur embarque trois extensions : `pdf` (lecteur PDF), `html` (aperçu des pages HTML) et `memory` (mémoire de l'agent). À chaque démarrage, il installe la version que porte le binaire et approuve ses capacités. Elles fonctionnent donc sans geste de l'administrateur.

Un rôle les utilise sans les nommer dans sa politique. Vous gardez trois moyens de les retirer.

- « Désactiver » dans `/admin/extensions` coupe l'extension pour tout le monde. Elle reste désactivée aux démarrages suivants, même quand une nouvelle version arrive.
- Une interdiction dans la politique d'un rôle ou de l'instance, famille `extensions`, la retire à ce rôle ou à tous.
- `LIGHTNESS_DEFAULT_EXTENSIONS=false` empêche le serveur d'en installer. Celles qui sont déjà installées deviennent des extensions ordinaires, que chaque rôle doit autoriser.

« Supprimer » ne suffit pas : le serveur réinstalle l'extension au démarrage suivant. Un modèle de workspace qui restreint les extensions s'applique aussi à celles-ci.

## Installer et approuver

Tout se passe dans `/admin/extensions`.

1. Envoyez le paquet avec le formulaire « Installer une version ». L'extension apparaît avec ses capacités et l'état « En attente d'approbation ».
2. Relisez les capacités demandées, puis cliquez sur « Approuver ces capacités ». L'approbation porte sur toutes les capacités demandées à la fois.
3. Autorisez l'extension dans la politique des rôles concernés, famille `extensions`, par son identifiant. Sans cette étape, personne ne la voit.

Une extension approuvée et autorisée se charge à l'ouverture suivante d'un workspace.

### Mettre à jour

Installer un paquet du même identifiant remplace la version installée. Une seule version existe à la fois.

- Si la nouvelle version ne demande aucune capacité nouvelle, elle garde l'état de la précédente, approuvée ou désactivée.
- Si elle demande une capacité nouvelle, elle repasse en attente. Tant qu'elle n'est pas approuvée, elle ne tourne plus du tout, même avec les capacités de l'ancienne version.
- Une capacité que la nouvelle version abandonne est perdue. La redemander plus tard est une nouvelle demande.

La priorité est conservée d'une version à l'autre. L'empreinte SHA-256 du paquet est enregistrée et son début s'affiche sur la page.

### Désactiver, réactiver, supprimer

- « Désactiver » coupe l'extension pour tous les rôles, quelles que soient les politiques.
- Une extension désactivée se réactive par « Approuver ces capacités ».
- « Supprimer » retire l'extension et ses fichiers. Les demandes qu'elle avait affichées restent dans les conversations, rendues par le noyau.

### Priorité

Un panneau peut viser un emplacement exclusif, qu'une seule extension occupe. Quand plusieurs extensions approuvées le demandent, la priorité la plus haute l'emporte. La priorité est un entier de -1000 à 1000. La page signale chaque emplacement disputé, avec l'extension qui l'occupe et celles qu'elle écarte.

La priorité décide aussi quelle extension résume la conversation, quand plusieurs ont la capacité `compaction`.

### Activation par rôle

Les rôles qui peuvent utiliser une extension se règlent dans les politiques, comme toute ressource (voir [exploitation.md](exploitation.md#rôles-et-politiques)). Une extension est active pour une personne si elle est approuvée, autorisée par la politique de son rôle et non interdite par la politique de l'instance. Un modèle de workspace peut encore la restreindre.

Les outils d'une extension arrivent avec elle. L'agent les voit sous le nom `<extension>_<outil>`, par exemple `qcm_ask`. Ils dépendent de la famille `extensions` et des capacités approuvées, pas de la famille `tools`, qui ne gouverne que les outils du noyau.

## Modèle d'isolation

### Un cadre sans origine

Chaque extension tourne dans des `<iframe sandbox="allow-scripts">`, sans `allow-same-origin`. Le cadre a une origine opaque. Il ne voit ni le document de l'application, ni ses cookies, ni le jeton CSRF, ni le stockage du navigateur de l'instance. Il n'envoie aucun cookie de session.

L'application crée un cadre caché par extension pour les outils, les menus, les actions et le résumé. Elle crée aussi un cadre par élément affiché, qu'il s'agisse d'une demande de la conversation, d'un panneau ou d'un rendu. Un cadre qui échoue n'emporte que son propre bloc.

### Des fichiers servis sous une politique stricte

Les fichiers d'une extension sont servis à l'adresse `/ext/<identifiant>/<empreinte du paquet>/<chemin>`, et seulement quand l'extension est approuvée. L'empreinte dans l'adresse garantit qu'un cadre n'exécute jamais un mélange de deux versions. Ces fichiers sont publics, sans session, puisqu'un cadre sans origine ne peut pas présenter de cookie. Ce sont des fichiers de code approuvés par l'administrateur, sans donnée d'utilisateur. Ils sont mis en cache un an, comme des fichiers immuables.

Chaque fichier porte cette politique de sécurité du contenu.

```
Content-Security-Policy: sandbox allow-scripts; default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'none'; form-action 'none'; base-uri 'none'; frame-ancestors 'self'
```

`connect-src 'none'` interdit tout accès réseau, y compris vers l'instance. `sandbox allow-scripts` impose l'isolation même si la page est ouverte hors de son cadre. Le cadre ne peut ni soumettre de formulaire ni charger de script tiers.

### Une API médiée

L'extension et l'application échangent par `postMessage`, selon le protocole de version 1. L'application ne traite que les messages des cadres qu'elle a créés, et vérifie la capacité de chaque requête avant de l'exécuter.

| Requête de l'extension | Capacité |
|---|---|
| `files.read`, `files.list`, `files.readBytes` | `files.read` |
| `files.preview` | `preview` |
| `files.write` | `files.write` |
| `conversation.read` | `conversation.read` |
| `interaction.answer`, `interaction.cancel` | `interactions`, et seulement depuis le cadre de cette demande |

| Appel de l'application | Capacité |
|---|---|
| `tool` | `tools` |
| `compaction` | `compaction` |
| `action`, `menu` | `actions`, `menus` |

Le contexte remis à l'extension à l'accueil porte le thème de l'interface, `light` ou `dark`, et l'application envoie un événement `theme` quand il change. Le SDK pose alors `data-theme` et `color-scheme` sur la racine du cadre. Une extension qui déclare ses couleurs avec `light-dark()` suit donc le thème sans autre code. Une extension qui l'ignore reste lisible : le navigateur peint un fond opaque derrière un cadre dont le schéma de couleurs diffère de celui de la page.

`files.readBytes` rend le contenu d'un fichier en base64, 16 Mio au plus. Au-delà, l'application refuse la lecture avec le code `too_large`.

Les écritures d'une extension passent par la garde du module WebAssembly avec l'acteur `plugin`. Un fichier existant n'est modifié que si l'agent en a lu la version actuelle. Elles sont ensuite publiées vers le serveur comme toute modification, avec les contrôles de droits et de quotas du serveur. Une lecture ou une écriture est limitée à 4 194 304 caractères.

Le serveur garde ses propres contrôles. Une demande naît sur le serveur, quand le modèle appelle un outil de type `interaction`. Le schéma de la réponse est calculé sur le serveur à ce moment-là, à partir du manifeste et des arguments de l'appel. Le navigateur ne fournit donc jamais le schéma qui le contrôle. La réponse est validée contre ce schéma, et une seconde soumission reçoit le résultat de la première. Un résumé proposé par une extension n'est accepté que si cette extension est active, approuvée pour `compaction`, et si le résumé passe les vérifications de taille et de coupe. Sinon le serveur revient à sa stratégie native.

Les pages de connexion, de sécurité et d'administration sont des pages serveur. Aucune extension n'y apparaît.

### Afficheurs de fichiers

Une extension qui a la capacité `viewers` déclare des afficheurs, chacun avec un identifiant, un titre et des suffixes de fichiers. Quand l'utilisateur ouvre un fichier dont le nom finit par l'un de ces suffixes, sans tenir compte de la casse, l'onglet de l'éditeur montre le cadre de l'extension à la place du texte. Pour un fichier texte, un bouton « Aperçu » et un bouton « Source » permettent de passer de l'un à l'autre. L'aperçu s'ouvre d'abord. Pour un fichier binaire, le cadre remplace le message « Ce fichier n'est pas du texte ».

Le cadre remplit la zone de l'éditeur. L'application lui envoie l'événement `file` quand le fichier change dans l'onglet et quand une révision est publiée. Si plusieurs extensions déclarent le même suffixe, la priorité la plus haute l'emporte, comme pour les emplacements exclusifs. Un afficheur qui ne répond pas dans les 5 secondes laisse place au comportement habituel de l'éditeur.

Les panneaux d'une extension qui a `files.read` reçoivent l'événement `files` à chaque révision publiée, pour relire ce qu'ils affichent.

### Aperçu des fichiers publiés

Une extension qui a la capacité `preview` demande, par `files.preview`, l'adresse d'un fichier du workspace. L'application obtient du serveur un jeton d'aperçu et rend l'adresse `/preview/<jeton>/<chemin>`. Le serveur y sert les fichiers de la dernière révision publiée. Les liens relatifs d'une page HTML, vers ses feuilles de style, ses images, ses scripts ou d'autres pages, fonctionnent donc sans réécriture. Une adresse qui finit par `/` sert le fichier `index.html` du dossier.

- Le jeton est aléatoire, lié à la personne et au workspace, et valable une heure. Le serveur le garde en mémoire, et un redémarrage les révoque tous. L'application réutilise le même jeton tant qu'il reste valable.
- Le serveur n'en délivre que si une extension active pour la personne a la capacité `preview`.
- À chaque requête, le serveur revérifie les droits de la personne sur le workspace : affiliation, politique de son rôle, emplacement de stockage, extension toujours active. Un jeton inconnu, expiré, des droits perdus ou un fichier absent reçoivent la même réponse 404.
- Le jeton n'apparaît dans aucun journal du serveur.

Chaque réponse de l'aperçu porte cette politique, avec `X-Content-Type-Options: nosniff`, `Cache-Control: no-store` et `Referrer-Policy: no-referrer`.

```
Content-Security-Policy: sandbox allow-scripts; default-src 'self' 'unsafe-inline' data: blob:; connect-src 'none'; form-action 'none'
```

La page affichée exécute ses scripts, mais sans origine : elle ne lit ni cookie ni document de l'application, ne joint aucun réseau et ne soumet aucun formulaire. Les fichiers d'une extension qui a la capacité `preview` sont servis avec `frame-src 'self'` en plus de leur politique habituelle. Le cadre de l'aperçu ne peut donc pas naviguer hors de l'instance, ce qui ferme la sortie de données par une redirection.

L'aperçu ne porte pas `frame-ancestors`. Son parent est le cadre de l'extension, qui n'a pas d'origine, et aucune valeur de cette règle n'accepte un tel parent. Une page qui connaît l'adresse peut donc la cadrer, sans rien pouvoir y lire. Le jeton de l'adresse est le seul accès, il expire au bout d'une heure et n'apparaît dans aucun journal.

### Instructions pour l'agent

Une extension qui a la capacité `context` peut déclarer `instructions`, un texte fixe de 4 000 caractères au plus, et `context_files`, jusqu'à 4 fichiers du workspace. Pour chaque personne chez qui l'extension est active, le serveur ajoute ce texte aux instructions de l'agent, après `AGENTS.md`, puis le contenu publié de chaque fichier, 16 Kio au plus chacun. Un fichier plus long est tronqué avec une mention, un fichier absent est ignoré. Le texte de chaque extension paraît sous un titre qui la nomme.

Ces ajouts guident l'agent sans lui donner aucun droit, comme `AGENTS.md` et les skills. Relisez les instructions et la liste des fichiers avant d'approuver : la page d'administration les affiche avec les capacités.

### Délais

- Un cadre affiché a 5 secondes pour signaler qu'il a rendu son contenu. Passé ce délai, le noyau rend le bloc lui-même.
- Un appel de l'application vers une extension expire après 30 secondes.
- Une extension a 20 secondes pour proposer un résumé. Sinon le serveur applique sa stratégie native.

## Rendu de secours

Une demande affichée dans la conversation appartient au noyau, pas à l'extension. Elle est enregistrée en base avec ses arguments, son schéma de réponse et son état. Elle survit donc à une extension absente, désactivée, supprimée, privée de la capacité `interactions` ou qui ne répond pas.

Dans ces cas, le noyau affiche la demande lui-même, avec la raison du secours.

- Un résumé de la demande, tiré de ses champs `question`, `title`, `text` ou `description`.
- Les données de la demande, en JSON.
- Le format de réponse attendu, quand la demande attend une réponse.
- Un champ pour répondre en JSON, quand la demande attend une réponse. Le serveur la valide comme une réponse venue de l'extension.
- La réponse enregistrée, une fois donnée.

L'utilisateur peut toujours annuler une demande en attente avec « Annuler la demande », et le tour reprend sans réponse. Il peut aussi arrêter le tour. Un panneau dont le cadre échoue laisse place au contenu par défaut de l'application, quand elle en prévoit un.
