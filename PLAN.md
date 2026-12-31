# Plan d'implémentation de `lightness` V1

Ce plan découpe `SPECS.md` en six phases livrables, puis ajoute une phase 6 qui sort du périmètre de la spécification : les serveurs MCP. Chaque phase se termine par des tests verts et un ou plusieurs commits. Les identifiants entre parenthèses (IAM-01, AC-06) renvoient aux exigences et aux critères d'acceptation de la spécification.

## 1. Contraintes de départ

- Licence AGPL-3.0-or-later. Les SDK publics (plugin serveur, extension Web) restent dans le même dépôt sous la même licence tant qu'aucune exception n'est décidée.
- Le shell et le système de fichiers viennent de `github.com/bornholm/hardness`. `go.mod` épingle la version publiée `v0.13.0`, sans `replace`.
- Les appels LLM passent par `github.com/bornholm/genai` (v0.50.0, tag publié). Un `go.work` local non commité pointe vers `../genai` pour développer contre la copie de travail.
- Premier fournisseur d'identité certifié : une forge Gitea, en OIDC. L'abstraction doit accepter GitLab, Google et tout fournisseur OIDC à découverte, plus GitHub qui ne parle que OAuth2.
- Commits au format Conventional Commits, une ligne de sujet, sans corps ni trailer.

## 2. Choix d'architecture

### 2.1 Pile technique

Je reprends les conventions de `xolo` et de `genai` pour que le code se lise comme les autres projets du mainteneur.

| Sujet | Choix |
|---|---|
| Serveur | Go, `net/http` et son `ServeMux`, structure hexagonale (`internal/core/{model,port,service}`, `internal/adapter`, `internal/http`, `internal/setup`) |
| Configuration | Variables d'environnement préfixées `LIGHTNESS_`, lues avec `caarlos0/env` |
| Stockage applicatif | GORM, SQLite (`ncruces/go-sqlite3`) par défaut, PostgreSQL en option. Les tests de store tournent sur les deux |
| Erreurs et journaux | `github.com/pkg/errors` avec `WithStack`, `log/slog` avec attributs typés |
| Pages serveur | `templ` et une feuille CSS écrite à la main pour la connexion, la liste des workspaces et l'administration. Pas de Tailwind, pour éviter une étape de build de plus |
| Application workspace | TypeScript, Vite, Preact. Elle porte le chat, les fichiers, le terminal et l'hôte d'extensions |
| Worker | Module WASM propre à `lightness`, compilé avec Go (`GOOS=wasip1`) à partir des paquets `vfs`, `shell`, `commands` et `api` de hardness |
| Plugins serveur | `hashicorp/go-plugin` en gRPC, contrat protobuf `lightness.plugin.v1` |
| Tests | `testing` de la bibliothèque standard, `httptest`, un faux fournisseur LLM et un faux IdP OIDC en mémoire, Playwright pour la recette de bout en bout |

### 2.2 Qui fait quoi

Le navigateur orchestre le tour d'agent et exécute les outils locaux dans le Worker. Le serveur reste la source de vérité de la conversation. Le navigateur ne renvoie jamais l'historique complet. Il ajoute des événements (message utilisateur, résultat d'outil local), et le serveur compose lui-même le contexte envoyé au fournisseur. Ce choix rend possibles la compaction côté noyau (CTX-01), la revérification du modèle à chaque envoi (LLM-01) et la reprise sur un autre appareil (STO-05).

```
Navigateur                                   Serveur
┌──────────────────────────────┐             ┌──────────────────────────────────┐
│ App workspace (Preact)       │  HTTPS/SSE  │ Session, autorisation (politiques)│
│  boucle de tour              │────────────▶│ Conversation, tours, interactions │
│  hôte d'extensions (iframes) │             │ Relais LLM (genai)                │
│ Worker lightness.wasm        │             │ Révisions, bail d'écriture        │
│  shell + VFS + garde WAR     │             │ Connecteurs local / s3 / webdav   │
└──────────────────────────────┘             │ Superviseur de plugins (go-plugin)│
                                             └──────────────────────────────────┘
```

### 2.3 Identité et fournisseurs d'identité

Une interface `identity.Provider` isole le protocole. Elle rend une identité normalisée : émetteur, sujet, email, drapeau « email vérifié », nom affiché.

- Implémentation `oidc`, fondée sur `coreos/go-oidc` et `golang.org/x/oauth2`. Découverte, PKCE, `state`, `nonce`, vérification du jeton d'identité, lecture de `email_verified`. Elle couvre Gitea, GitLab, Google et Keycloak par simple configuration.
- Implémentation `github`, OAuth2 pur. L'émetteur vaut `https://github.com`, le sujet est l'identifiant numérique du compte, et l'email vient de `/user/emails` en ne gardant que l'adresse principale marquée vérifiée.

Plusieurs fournisseurs peuvent coexister. La configuration se fait par variables `LIGHTNESS_IDP_<NOM>_{TYPE,ISSUER,CLIENT_ID,CLIENT_SECRET_REF,SCOPES}`. L'identité interne est la paire émetteur et sujet (IAM-01). L'email ne sert qu'à l'affiliation.

La session est un cookie opaque, `HttpOnly`, `Secure`, `SameSite=Lax`, dont l'état vit en base. Les requêtes d'écriture exigent un jeton CSRF. Chaque requête protégée réévalue l'affiliation et les politiques publiées, ce qui donne la révocation d'IAM-03 sans attendre l'expiration de la session.

Récupération de l'accès administrateur : `LIGHTNESS_BOOTSTRAP_ADMINS` liste des emails qui obtiennent le rôle administrateur même si aucune règle ne correspond. C'est une réponse provisoire à la décision ouverte n° 4.

### 2.4 Affiliations et politiques

- Les règles d'affiliation sont ordonnées. Un sélecteur est un email exact ou un domaine exact. La première correspondance gagne, l'absence de correspondance refuse (IAM-02). Le jeu de règles est versionné : l'administrateur édite un brouillon, le simule sur une adresse, puis le publie.
- Une politique est un document JSON versionné, pour l'instance ou pour un rôle. Elle porte les outils et commandes shell, les limites d'exécution, les extensions, les modèles LLM et les emplacements de stockage.
- Le moteur `policy.Evaluate` calcule les droits effectifs. L'ordre est fixe : interdiction d'instance, interdiction de rôle, autorisation de rôle, restriction du modèle de workspace. Un modèle de workspace ne peut que restreindre (POL-01). Chaque décision porte la référence de la règle qui l'a produite, que l'interface affiche sans exposer la configuration (POL-02).
- Tous les handlers passent par ce moteur. Aucun contrôle d'accès ne dépend de l'interface.

### 2.5 Relais LLM

- Le catalogue stocke fournisseurs et modèles : identifiant stable, type genai (`openai`, `anthropic`, `mistral`, etc.), URL de base, mode d'authentification, fenêtre de contexte, budget de sortie, rôles autorisés. Aucun secret brut n'y figure. Une référence de secret a la forme `env:NOM` ou `file:/chemin` et se résout côté serveur au moment de l'appel (LLM-02).
- Mode jeton utilisateur (LLM-03). Chaque fournisseur en mode OIDC déclare un client OAuth2 distinct de celui de la connexion : émetteur ou endpoints, audience, scopes. L'utilisateur relie son compte une fois par un flux code d'autorisation avec PKCE. Le serveur chiffre le jeton d'accès et le jeton de renouvellement (AES-GCM, clé référencée par `LIGHTNESS_TOKEN_ENCRYPTION_KEY_REF`) et les renouvelle avant expiration. Le jeton d'identité de connexion n'est jamais transmis.
- L'injection passe par `provider.CommonOptions.Transport`. Un `RoundTripper` lit le jeton dans le contexte de la requête, pose `Authorization: Bearer`, refuse toute redirection vers une autre origine et masque l'en-tête dans les journaux.
- Découverte des modèles. Un fournisseur peut lister lui-même ses modèles par `GET <URL de base>/models`, lu avec l'identifiant du mode. En mode jeton utilisateur, chacun reçoit la liste que le fournisseur accorde à son compte, gardée 5 minutes. Ces modèles ne sont pas des lignes du catalogue : leur identifiant est `<fournisseur>/<nom>`, et une politique les autorise en bloc par `<fournisseur>/*` ou un par un. Avant la liaison du compte, le catalogue montre une entrée `<fournisseur>/@link` qui mène à la liaison. Le fournisseur reste l'arbitre : le relais vérifie à chaque envoi que le modèle figure dans la liste de l'utilisateur.
- Aucun repli. Modèle retiré, jeton absent ou non renouvelable : le serveur répond par une erreur typée (`model_not_allowed`, `reauth_required`) et l'interface demande une action à l'utilisateur (LLM-04, AC-03).
- Le flux de réponse part vers le navigateur en SSE. Le modèle et le fournisseur réellement utilisés sont enregistrés sur le tour (LLM-05).

### 2.6 Workspaces, révisions et connecteurs

- Un workspace a un identifiant opaque (UUID aléatoire), un propriétaire, un emplacement et une révision courante. Toute lecture ou écriture vérifie le propriétaire côté serveur. Un workspace étranger et un workspace inexistant donnent la même réponse 404 (WS-02, AC-04).
- Dans un emplacement, chaque workspace vit sous `ws/<id>/`. Les contenus sont adressés par leur SHA-256 dans `ws/<id>/objects/`. Un manifeste liste chemin, empreinte, taille et mode pour une révision.
- Publication d'un lot (STO-03). Le navigateur téléverse les contenus manquants en écriture provisoire, puis envoie le lot : identifiant d'opération, révision de base, jeton de bail, suppressions, ajouts. Le serveur vérifie propriété, droits, chemins normalisés, empreintes, quotas et révision. Il promeut les objets puis publie le manifeste et avance le pointeur de révision dans une seule transaction de base. Tant que la transaction n'a pas abouti, la révision précédente reste la seule visible. Un identifiant d'opération déjà appliqué renvoie le résultat enregistré sans rien republier (AC-05).
- Bail d'écriture (STO-04). Un onglet obtient un bail porteur d'un compteur. La reprise par un second onglet incrémente le compteur. Un lot qui présente un compteur périmé est refusé.
- Contrat de connecteur (STO-02) : `Get`, `PutProvisional`, `Promote` avec vérification d'intégrité, `Delete`, `List` et `Diagnose`. Trois implémentations, `local-server`, `s3` (minio-go) et `webdav`. Une suite de conformité `storagetest` s'applique à toutes, avec injection de pannes pendant la publication.
- Les modèles de workspace sont versionnés et immuables une fois publiés. La création résout les dépendances, bloque sur une dépendance obligatoire absente, signale puis omet une dépendance facultative, et publie la révision initiale par le même chemin de commit, donc tout ou rien (WS-03, WS-04).
- Suppression (STO-06). Le workspace passe d'abord à l'état supprimé en base, ce qui le rend inaccessible. Le nettoyage du connecteur suit. Un nettoyage en échec reste visible de l'administrateur et peut être relancé.
- Sauvegarde et restauration : une commande `lightness backup` exporte la base et la liste des objets référencés. Un test restaure les deux et vérifie la cohérence des manifestes (STO-05).

### 2.7 Worker et *write after read*

Hardness ne suit ni les lectures ni les versions de fichiers. Son module WASM crée toujours sa session avec le système de fichiers par défaut. `lightness` compile donc son propre module, `cmd/lightness-wasm`, qui garde l'ABI de hardness (`hardness_alloc`, `hardness_call`, etc.) pour réutiliser l'hôte JavaScript existant.

Depuis hardness v0.4.0, un script lance un module WebAssembly (WASI preview 1) qu'il tient comme fichier exécutable du workspace. Le navigateur exécute le module, et chaque appel WASI revient au shell, qui le sert depuis le système de fichiers gardé : la règle de lecture préalable s'applique donc aux écritures d'un module. Un module compilé par Go ouvre tout fichier en lecture et écriture, même pour le lire. La garde reporte alors son contrôle à la première écriture (`Write`, `WriteAt`, `Truncate`) d'un fichier existant ouvert ainsi sans troncature. Le droit s'appelle `wasm` dans la famille des commandes shell. C'est un identifiant réservé que `*` ne couvre pas : `policy.Set.ShellCommands` l'ajoute aux refus tant que le rôle ne le nomme pas.

Les modèles de workspace, les skills et les modules du shell se définissent par des fichiers dans un dossier du serveur (`LIGHTNESS_DEFINITIONS_DIR`, paquet `internal/definitions`), pensé comme le clone d'un dépôt git. L'administration n'a plus de formulaire pour les écrire. Le serveur applique le dossier au démarrage, sur la page `/admin/definitions` ou par `lightness definitions sync`, et n'applique rien tant qu'une définition est invalide. Une définition nouvelle arrive désactivée (`model.Definition`). Ce qui existait avant reste en service, marqué « Hors dossier », et `lightness definitions export` l'écrit sous forme de dossier.

Le même dossier porte des collections (`collections/<clé>/`, manifeste facultatif `collections/<clé>.yaml`) : des arborescences de fichiers que les extensions lisent, sans que le serveur sache ce qu'elles contiennent. Le serveur ne les copie pas en base, il les sert depuis le disque (`definitions.CollectionFiles`, `definitions.CollectionRead`, `os.Root`, sans lien ni `.git`). Une collection se lit quand un administrateur l'a activée, que la politique du rôle l'admet (famille `collection`) et qu'une extension active a la capacité `collections.read`.

Le dossier des définitions porte aussi les extensions Web : `extensions/<id>.zip` s'installe à la synchronisation et attend l'approbation d'un administrateur, sauf si `extensions/<id>.yaml` dit `enabled: true`. Une extension désactivée par un administrateur le reste.

L'extension `pdf` donne à l'agent `pdf_read` (texte des pages et couleurs utilisées), et la description de `shell_exec` nomme les commandes que le rôle peut lancer. L'extension `design` propose aussi `design_create`, qui guide la création d'un design system du workspace sous `design-systems/<id>/` ; le catalogue lit ces design systems avant ceux des collections.

L'extension `design` (`extensions/design`, non livrée par défaut) porte en JavaScript le catalogue et la composition d'eskiss. Elle lit le YAML avec js-yaml, dépendance de développement de `web/` que `extensions/build.sh` copie dans l'archive, comme pdf.js pour l'extension `pdf`. Elle lit les collections de type `design` (disposition d'OpenDesign ou dépôt de plugins eskiss), donne à l'agent `design_search`, `design_show` et `design_use`, écrit le brief et ses fichiers sous `.design/` dans le workspace, et un panneau choisit le design system du workspace.

L'administrateur tient ainsi un catalogue de modules ajoutés au shell comme commandes (`model.ShellModule`, `service.ShellModules`, page `/admin/modules`). Le serveur valide la structure du binaire (imports de `wasi_snapshot_preview1` et, depuis hardness v0.12.0, des quatre fonctions de `hardness_dl` qui chargent des bibliothèques, export `_start`), refuse un nom déjà pris par le shell, et sert le code par empreinte sur `/api/shell-modules/{sha256}` aux utilisateurs connectés. La session liste les modules activés que la politique admet sous leur nom, et `*` les couvre. Depuis hardness v0.11.0, la page les déclare au Worker comme modules chargés au premier usage (`lazy: true`), avec leur URL absolue : le shell connaît leurs noms dès le départ, et le Worker ne télécharge et ne compile le code qu'avant le premier script qui en nomme un, ou pendant ce script, par une requête synchrone, quand le nom est construit. Un module dont le code ne charge pas échoue à son lancement, avec la raison sur sa sortie d'erreur, sans arrêter le script ni le shell. Une commande d'outil serveur du même nom l'emporte sur un module.

Depuis hardness v0.8.0, un module peut avoir une base : une archive tar que le shell décompresse sous un dossier, en lecture seule, hors des instantanés et des quotas. `module.yaml` la nomme avec le dossier, sous `/usr` ou `/opt` pour ne jamais masquer un fichier du workspace. Le serveur la sert par empreinte comme le code, et la page la passe au Worker avec les modules. Une écriture dans la base copie le fichier dans le workspace : le sandbox exporte donc `PYTHONDONTWRITEBYTECODE=1`, sans quoi Python y écrirait ses `__pycache__`. `misc/modules/hardness-modules.sh` installe dans un dossier de définitions les modules de la release de hardness épinglée : `python3` avec sa bibliothèque, `sqlite3` et `jq`, vérifiés par SHA-256. Depuis hardness v0.12.0, la base de `python3` réunit la bibliothèque compilée et `python-data.tar.gz` (numpy et pandas, chargés par `dlopen`) en une seule archive, et `--no-data` garde la bibliothèque seule. Depuis hardness v0.13.0, la base n'est plus chargée au démarrage du shell : `ModuleBases` (`web/src/lib/modules.ts`) la télécharge avant le premier script qui nomme le module, par la règle de `prepare` de hardness, et `HardnessWorker.addBase` la décompresse dans le shell, qui la garde après un redémarrage. `Shell.run` s'en charge pour l'agent comme pour le terminal. Un script qui construit le nom fait tourner le module sans sa base ; `ExecResult.commands` le montre, et la page charge la base pour les scripts suivants en le disant sur la sortie d'erreur. Une base qui ne charge pas arrête le script avant son lancement, et le suivant réessaie.

hardness v0.11.0 apporte aussi `hardness-tools.wasm`, un programme WASI qui porte `unzip`, `zip`, `tar`, `gzip`, `gunzip`, `zcat`, `file`, `od`, `xxd` et `base64`. `make wasm` le construit depuis le module Go épinglé, sans passer par les assets de la release, et le binaire l'embarque. Le serveur le sert par empreinte sur `/api/shell-tools/{sha256}`, aux utilisateurs connectés, compressé en gzip quand le navigateur l'accepte (4,7 Mo, 1,3 Mo compressés), et la session donne cette adresse dans `shell_tools`. La page déclare les dix noms avec `hardnessTools(url)`, qui partagent un seul téléchargement et une seule compilation. `sandbox.Tools` (hors WASM, pour ne pas alourdir `lightness.wasm`) donne ces noms au serveur : ils sont réservés comme les commandes du shell, et la description de `shell_exec` les cite parmi les commandes que la politique admet.

- Le paquet `internal/war` contient la règle, en Go pur, testable sur le serveur. Une version de fichier est le SHA-256 de son contenu.
- `guardfs` enveloppe `vfs.Memory`. Chaque requête au module porte un acteur, `agent` ou `human`, et une origine. Pour l'agent, une lecture effective (ouverture en lecture suivie d'au moins un `Read` abouti) enregistre le couple chemin et version. Toute mutation d'un fichier existant (ouverture en écriture ou en ajout, troncature, `Rename`, `Remove`, `Chmod`, `Chtimes`) exige que la version enregistrée soit la version courante. Sinon l'appel échoue avec une erreur qui demande de relire. `Stat` et `ReadDir` n'enregistrent rien (WAR-01).
- Les redirections du shell, `sed -i`, `mv`, `rm`, `tee` et `cp` passent tous par `vfs.FileSystem`, donc par la garde. Un test paramétré parcourt chaque chemin de mutation.
- Une lecture ne compte qu'à partir de la requête suivante. Un script qui lit puis écrit d'un seul geste (`sed -i`, `cat f > /dev/null; echo x > f`) n'a rien montré à l'agent, donc il est refusé. Les tests ont trouvé ce trou dans la première version de la garde.
- Une lecture compte quand elle va jusqu'à la fin du fichier. `head -n 1` sur un gros fichier, `ls -l` ou `test -f` ne comptent pas.
- L'agent connaît une version qu'il a lui-même écrite. Il peut donc créer un fichier puis le compléter dans le même script.
- Une extension ou un outil serveur (acteur `plugin`) peut remplacer un fichier dont la version actuelle est celle qu'il a écrite en dernier : personne ne l'a changé depuis. Ce souvenir vit dans l'onglet, sans être sauvegardé. Sans lui, un second `design_use` échouait sur les fichiers de `.design/` que le premier avait écrits.
- La garde compare le mode d'accès au lieu de tester les drapeaux bit à bit. Sous WASI, `O_RDONLY` n'est pas nul, et un test natif ne le montre pas. Un essai du module compilé pour WASI reste donc nécessaire.
- L'acteur `human` n'a pas besoin d'avoir lu, mais chacune de ses écritures change la version et invalide les lectures de l'agent (WAR-03, AC-06).
- Les lectures enregistrées sont des données structurées. Elles sont sérialisées avec l'état du workspace côté serveur, survivent au redémarrage du Worker et ne dépendent pas de la compaction (CTX-03).
- Le serveur revérifie. Dans un lot, chaque fichier existant modifié par l'origine `agent` ou `plugin` déclare la version lue, et le serveur la compare au manifeste de la révision de base (WAR-02).
- Budget (AGT-02). La politique effective produit la configuration du module : délai (10 s par défaut, plafonné par l'instance), nombre de commandes, tailles de sortie, de fichiers et de mémoire, listes de commandes admises. Le terminal humain utilise le même module et les mêmes listes.
- Arrêt (AGT-03). `Stop` appelle `interrupt()`, qui restaure le dernier état complet. Les lots ne partent qu'après la fin d'un appel d'outil, donc un script interrompu ne publie rien.

### 2.8 Tours, outils et interactions

- Un tour a un état : `running`, `waiting_interaction`, `interrupted`, `failed`, `done`. Les messages sont ordonnés et immuables.
- Chaque pas appelle `POST /api/workspaces/{id}/turns/{turn}/steps`. Le serveur revérifie le modèle, compose le contexte, appelle le fournisseur, diffuse les deltas et enregistre le message de l'assistant avec ses appels d'outils.
- Le catalogue d'outils envoyé au modèle vient des droits effectifs : outils du noyau, outils des extensions Web actives, outils serveur exposés à l'agent. Chaque appel est étiqueté local ou serveur.
- Un résultat d'outil local est posté une fois, indexé par l'identifiant de l'appel. Un outil serveur s'exécute par `POST .../tool-calls/{id}/invoke` et le serveur enregistre lui-même le résultat.
- Une interaction (EXT-04) est une ligne en base : tour, propriétaire, schéma JSON, version du moteur de rendu, état. La réponse est validée contre le schéma, puis acceptée par une mise à jour conditionnelle `pending → answered`. Une seconde soumission identique reçoit le résultat de la première sans créer d'événement (AC-08).
- À la reconnexion, un tour `running` sans onglet actif passe à `interrupted`, sauf si son pas tourne encore ou si sa réponse n'a été reçue par aucune page : la page qui s'ouvre le reprend alors. Le serveur ne relance rien seul et ne rejoue aucun appel à effet externe.

### 2.9 Instructions, skills et compaction

- Sources de skills : `AGENTS.md` du workspace, dossiers `skills/` du système de fichiers monté, skills administrés et versionnés en base. Les identifiants sont qualifiés (`workspace:nom`, `admin:nom@version`), donc un skill local ne masque jamais un skill administré (SKL-02).
- Le catalogue part dans le prompt système. Le contenu se charge à la demande par un outil du noyau `load_skill`.
- Compaction (CTX-01, CTX-02). Le budget vient de la fenêtre de contexte configurée pour le modèle et d'un estimateur de tokens. L'historique complet reste en base. Le contexte envoyé est une vue recalculée. La stratégie native résume les échanges anciens par un appel au même modèle, garde les instructions, les échanges récents et tout appel ou interaction non résolu, puis retombe sur la troncature de `genai/agent/loop` si le résumé échoue. Une extension autorisée peut proposer un résumé. Le noyau le valide (taille, présence des éléments protégés) et revient à la stratégie native en cas d'échec. Si le budget reste insuffisant, l'envoi est bloqué avec une explication (AC-07).

### 2.10 Extensions Web

- Un paquet d'extension est une archive : `manifest.json` (identifiant, version, version du SDK, capacités, contributions) et ses fichiers. L'administrateur installe une version précise. L'empreinte du paquet est enregistrée. Une mise à jour qui demande une capacité nouvelle repasse par l'approbation (EXT-01).
- Chaque extension tourne dans une iframe `sandbox="allow-scripts"`, sans `allow-same-origin`, servie avec une CSP stricte qui interdit tout réseau. Elle ne voit ni le DOM principal, ni les cookies, ni les jetons (EXT-03).
- La communication passe par `postMessage`. L'hôte vérifie chaque appel contre les capacités accordées. Le SDK public `@lightness/extension-sdk` enveloppe ce protocole.
- Contributions : panneaux, menus, barre d'actions, rendu de messages et d'outils, outils, stratégie de compaction. Un emplacement exclusif disputé se résout par une priorité configurée, affichée dans l'administration (EXT-02).
- Les écrans de connexion, de sécurité et d'administration sont des pages serveur hors de portée des extensions.
- Les trois extensions de référence (QCM, formulaire, diagramme) vivent dans `extensions/` et n'utilisent que le SDK public. Le noyau fournit un rendu de secours textuel et un bouton d'annulation pour toute interaction dont l'extension manque (EXT-05).

### 2.11 Plugins serveur

- Contrat `lightness.plugin.v1` : `Describe` rend les outils (identifiant qualifié, schémas d'entrée et de sortie, budgets, effets déclarés), `Invoke` exécute un appel borné. La version du contrat fait partie de la poignée de main. Une version incompatible n'est pas activable (SRV-01, SRV-02).
- Le SDK Go vit dans `sdk/plugin`, module Go séparé, pour qu'un plugin ne dépende pas du noyau.
- L'opérateur dépose un fichier par plugin dans `LIGHTNESS_PLUGINS_DIR` : chemin du binaire, SHA-256, version, limites, destinations sortantes approuvées. Le superviseur vérifie l'empreinte avec `SecureConfig`. L'interface d'administration ne fait qu'activer par rôle des outils déjà déployés.
- Isolation (SRV-05), sous Linux : utilisateur système dédié, `rlimit` CPU, mémoire, fichiers et processus, environnement vidé, répertoire de travail éphémère, dossier durable et chemins en lecture seule si le descripteur les donne (phase 18), espace de noms réseau sans interface. Le superviseur teste ces contrôles au démarrage. S'il ne peut pas les appliquer, il ne lance pas le plugin. Un drapeau `LIGHTNESS_PLUGINS_INSECURE_DEV` lève ce refus pour le développement et l'affiche en rouge dans l'administration.
- Autorisation à chaque appel, indépendante du catalogue montré au modèle (SRV-04, AC-09). L'exposition à l'agent et l'exposition au shell sont deux droits distincts. Un effet de transmission ou de modification externe exige une destination approuvée et une confirmation humaine enregistrée.
- Données (SRV-06). Le plugin reçoit les arguments validés et les pièces explicitement jointes. Sa tâche de fond lit aussi, à travers le serveur, les fichiers des emplacements qu'on lui désigne, par leur nom relatif (phase 18). Un fichier produit revient au navigateur, qui le propose à l'enregistrement et l'écrit par la couche de mutation avec l'origine `plugin`.
- Annulation et incident (SRV-07). `Stop` annule le contexte gRPC. Un résultat tardif est jeté. Un plantage marque l'outil indisponible et produit un identifiant d'incident. Si l'effet déclaré est externe et que l'appel n'a pas rendu, l'état enregistré est « État de l'action externe inconnu ».
- Outil de référence `documents.render_pdf` dans `plugins/render-pdf` : Markdown en entrée, PDF en sortie, en Go pur, sans réseau (SRV-08).

### 2.12 Audit

Chaque invocation d'outil serveur, publication de politique, connexion refusée et reprise de bail écrit une ligne d'audit : identifiant de corrélation, acteur, workspace, outil, décision, statut, dates, durée. Ni jeton, ni secret, ni contenu métier.

### 2.13 Serveurs MCP distants

Un serveur MCP est une source d'outils serveur de plus, à côté des plugins. Ses outils entrent dans le même catalogue, sous les mêmes politiques, le même audit et les mêmes confirmations.

- Le navigateur ne parle jamais à un serveur MCP. Le serveur `lightness` porte le client, les secrets et le journal, comme pour le relais LLM.
- Transport : Streamable HTTP seulement, par le SDK officiel `modelcontextprotocol/go-sdk`. Le client n'ouvre pas le flux SSE permanent et ne s'appuie sur aucune session du protocole, que la version 2026-07-28 de la spécification retire. Il n'utilise que `tools/list` et `tools/call`. Les ressources, les prompts, le sampling et l'élicitation restent hors périmètre, tout comme le transport stdio.
- Déclaration : l'administrateur ajoute un serveur dans `/admin/mcp`, comme un fournisseur LLM. Il n'y a pas de binaire à déployer, donc pas d'étape d'opérateur. Un secret reste une référence `env:NOM` ou `file:/chemin`, que l'opérateur provisionne.
- Sortie réseau : le serveur `lightness` n'appelle que l'origine déclarée et refuse toute redirection vers une autre. Il refuse aussi les adresses de bouclage, privées et de lien local, après résolution du nom, sauf pour les hôtes que l'opérateur liste dans `LIGHTNESS_MCP_ALLOWED_HOSTS`. Sans cette garde, la page d'administration permettrait d'atteindre le réseau interne.
- Découverte : « Actualiser » appelle `tools/list` et enregistre un instantané de chaque outil, avec son nom, sa description, son schéma d'entrée et leur empreinte. Un outil nouveau ou dont l'empreinte change reste suspendu jusqu'à l'approbation de l'administrateur, qui voit la différence. Le serveur distant ne peut donc pas changer une description après coup pour détourner l'agent.
- Identifiant : `<serveur>.<outil>`, dans l'espace de noms des outils serveur. Un identifiant de serveur MCP ne peut pas reprendre celui d'un plugin.
- Effet : l'administrateur classe chaque outil en `read`, `transmit` ou `modify_external`. Les annotations MCP (`readOnlyHint`, `destructiveHint`) préremplissent le choix sans jamais le décider. Un outil non classé vaut `modify_external`, donc une confirmation humaine à chaque appel. La destination approuvée est l'origine du serveur.
- Résultat : le texte et le contenu structuré reviennent comme résultat d'outil. `isError` donne une erreur d'outil. Un contenu binaire devient un fichier produit, proposé à l'enregistrement et écrit par la couche de mutation. Budgets par défaut des plugins : 8 Mio et 30 s par appel.
- Annulation et incident : `Stop` annule la requête HTTP. Un appel à effet extérieur sans réponse reçoit « État de l'action externe inconnu » et n'est jamais relancé.

#### Identité transmise au serveur MCP

Le jeton d'identité de la connexion et le cookie de session ne quittent jamais `lightness` (SRV-06). Chaque serveur MCP choisit un mode d'authentification parmi cinq.

| Mode | Ce que le serveur MCP reçoit | Usage |
|---|---|---|
| `none` | rien | serveur public ou de test |
| `static` | des en-têtes fixes, dont un secret par référence | clé d'API partagée par l'instance |
| `user_key` | la clé personnelle de l'utilisateur, dans l'en-tête choisi | service où chacun a sa propre clé d'API |
| `assertion` | un JWT signé par `lightness`, valable 60 s | passer l'identité de l'utilisateur et le workspace à un service de l'organisation |
| `oauth_user` | le jeton OAuth de l'utilisateur pour ce serveur | service qui a ses propres comptes |

- Mode `assertion`. Le JWT porte `iss` (URL de l'instance), `aud` (URL du serveur MCP), `sub` (identifiant interne de l'utilisateur), `email`, `role`, `workspace`, `tool` et `jti` (identifiant de l'appel). La clé de signature vient de `LIGHTNESS_MCP_SIGNING_KEY_REF`, en Ed25519. `/.well-known/jwks.json` publie les clés publiques, avec deux clés pendant une rotation. Le serveur MCP vérifie la signature, l'audience et l'expiration.
- Mode `user_key`. L'administrateur choisit l'en-tête par un gabarit, `Authorization: Bearer {{user.key}}` par défaut, et peut donner un texte d'aide et l'adresse où obtenir une clé. Chaque utilisateur enregistre, remplace, teste ou retire sa clé dans « Mes connexions » (`/connections`). La clé est chiffrée comme les jetons LLM et ne revient jamais au navigateur.
- Mode `oauth_user`. Il reprend le mécanisme du jeton utilisateur des fournisseurs LLM (2.5) : flux code d'autorisation avec PKCE, paramètre `resource` fixé à l'URL du serveur MCP (RFC 8707), jetons chiffrés et renouvelés, erreur typée `reauth_required`. Les endpoints sont configurés à la main. La découverte par les métadonnées de ressource protégée viendra ensuite. L'utilisateur relie et délie son compte dans « Mes connexions ».
- Modes personnels (`user_key`, `oauth_user`). Ils exigent `LIGHTNESS_TOKEN_ENCRYPTION_KEY_REF`. Sans clé ni compte relié, les outils du serveur ne sont pas proposés au modèle, la commande du shell échoue avec `reauth_required` en nommant « Mes connexions », et le workspace l'annonce. Une réponse 401 ou 403 donne `reauth_required`, sans repli sur un autre mode. Un appel fait pour un utilisateur porte toujours son propre secret. Changer l'URL, le mode ou le client OAuth d'un serveur, ou le supprimer, efface les secrets de ses utilisateurs.
- Gabarits. Les valeurs d'en-tête acceptent des variables d'une liste fermée, sans logique : `{{user.id}}`, `{{user.email}}`, `{{user.name}}`, `{{user.role}}`, `{{workspace.id}}`, `{{workspace.name}}`, `{{call.id}}`, `{{secret}}` (mode `static` seulement) et `{{user.key}}` (mode `user_key` seulement). Une variable inconnue fait refuser la configuration. Les variables de workspace ne valent que dans un argument imposé, parce que « Actualiser » et le test d'une connexion n'ont pas de workspace. Une valeur qui contient un retour à la ligne ou un caractère hors ASCII est encodée ou refusée avant l'envoi. Un en-tête d'identité non signé ne vaut que si le serveur MCP fait confiance à l'appelant par un autre moyen, par exemple le secret du mode `static`. La documentation recommande `assertion`.
- Arguments imposés. L'administrateur peut lier un argument d'un outil à une variable, par exemple `workspace_id` à `{{workspace.id}}`. L'argument disparaît du schéma montré au modèle et `lightness` le pose lui-même à chaque appel. Le modèle ne peut donc pas viser le workspace d'un autre. La valeur prend le type que déclare la propriété (texte, entier, nombre ou booléen).
- Transparence. La page d'administration et « Mes connexions » listent, par serveur, les données d'identité et le secret personnel transmis. La confirmation d'un appel à effet extérieur nomme la destination.

#### Outils serveur dans le shell

La famille `server_tools_shell` prend effet. Un outil serveur autorisé pour le shell devient une commande, pour l'agent comme pour le terminal.

- Une commande par source, une sous-commande par outil : `documents render_pdf`, `crm search`. Le Worker appelle lui-même `POST /api/workspaces/{id}/shell-calls/{commande}` par les commandes distantes de hardness (requête synchrone, jeton CSRF de la session en `Bearer`), et le serveur autorise, journalise et exécute. La page ne peut pas répondre de façon synchrone au Worker, d'où ce choix.
- Arguments tirés du schéma d'entrée : `--cle valeur` pour un type simple, `--cle` pour un booléen, l'option répétée pour un tableau, `--json` pour passer l'objet entier. Une propriété peut recevoir l'entrée standard. `--help` est généré depuis le schéma et la description.
- Sortie : le texte ou le JSON du résultat sur la sortie standard, l'erreur sur la sortie d'erreur avec un code de retour non nul. Un contenu binaire part sur la sortie standard, pour une redirection vers un fichier. La redirection passe par la garde *write after read* comme toute écriture du shell.
- Seuls les outils classés `read` sont exposables au shell. Un script s'arrête au bout de 10 s et ne peut pas attendre une confirmation humaine. Les autres outils restent des outils de l'agent.
- Le temps d'un appel compte dans le délai du script. Une limite `shell_tool_calls` par script s'ajoute aux limites d'exécution des politiques.

## 3. Arborescence cible

```
cmd/lightness/            serveur et sous-commandes (serve, backup, restore, verify ; le schéma migre à l'ouverture de la base)
cmd/lightness-wasm/       module WASM du Worker
internal/core/model/      types du domaine
internal/core/port/       interfaces des stores et des services externes
internal/core/policy/     moteur de droits effectifs
internal/core/service/    cas d'usage
internal/war/             règle write after read
internal/guardfs/         enveloppe de vfs.FileSystem
internal/adapter/gorm/    stores SQLite et PostgreSQL
internal/adapter/storage/ connecteurs local, s3, webdav et suite storagetest
internal/adapter/netguard/ garde de sortie réseau des emplacements personnels
internal/adapter/identity/ fournisseurs oidc et github
internal/adapter/llm/     fabrique de clients genai, transport Bearer
internal/plugin/          superviseur go-plugin
internal/mcp/             client MCP, découverte, gabarits et assertion signée
internal/http/            serveur, middlewares, handlers API et pages templ
internal/setup/           composition
sdk/plugin/               SDK des plugins serveur (module Go séparé)
sdk/web/                  SDK des extensions Web (paquet TypeScript)
web/                      application workspace (Vite, Preact)
extensions/               qcm, form, diagram
plugins/render-pdf/       outil de référence
test/e2e/                 recette de bout en bout
docs/                     exploitation, sécurité, SDK
```

## 4. Phases

### Phase 0 : amorçage

1. Dépôt, licence, `go.mod`, `Makefile` (`build`, `generate`, `test`, `lint`, `build-wasm`, `web`), `.gitignore`.
2. Configuration, journalisation, serveur HTTP, page d'état `/healthz`.
3. Connexion à la base, migrations, aide de test `eachBackend`.
4. Chaîne `templ`, feuille de styles, gabarit de page, jetons de design tirés des maquettes.
5. Squelette Vite de l'application workspace, embarqué dans le binaire par `go:embed`.

Terminé quand `make build test` passe et que le binaire sert une page.

### Phase 1 : socle

1. `identity.Provider`, implémentations `oidc` et `github`, faux IdP de test. (IAM-01)
2. Sessions, CSRF, middleware d'authentification.
3. Règles d'affiliation versionnées, simulation, administrateurs d'amorçage. (IAM-02, AC-01)
4. Documents de politique, moteur de droits effectifs, explication des refus. (POL-01, POL-02, IAM-03)
5. Catalogue des fournisseurs et modèles, références de secrets. (LLM-01, LLM-02)
6. Liaison de compte OAuth2 pour le mode jeton utilisateur, coffre chiffré, renouvellement. (LLM-03)
7. Relais de complétion en SSE avec erreurs typées. (LLM-04, LLM-05, AC-02, AC-03)
8. Pages d'administration : affiliations, rôles et politiques, fournisseurs et modèles.

Terminé quand les tests AC-01, AC-02 et AC-03 passent contre le faux IdP et le faux fournisseur.

### Phase 2 : workspaces

1. Contrat de connecteur et suite de conformité. (STO-02)
2. Connecteurs `local-server`, `s3`, `webdav`, diagnostic. (STO-01)
3. Emplacements administrés, quotas, rôles autorisés.
4. Workspaces, isolation par propriétaire. (WS-01, WS-02, AC-04)
5. Révisions, téléversement provisoire, commit idempotent. (STO-03)
6. Bail d'écriture et reprise. (STO-04, AC-05)
7. Modèles de workspace versionnés, création atomique. (WS-03, WS-04)
8. Import, renommage, téléchargement, export d'archive, suppression. (STO-06)
9. Sauvegarde et restauration. (STO-05)
10. Pages : liste et création de workspace, administration des emplacements et des modèles.

Terminé quand la suite de conformité passe sur les trois connecteurs avec injection de pannes, et que AC-04 et AC-05 passent.

### Phase 3 : agent

1. `internal/war` et `internal/guardfs`, avec le test qui parcourt tous les chemins de mutation. (WAR-01, WAR-02, WAR-03)
2. `cmd/lightness-wasm`, acteur par requête, configuration dérivée de la politique. (AGT-01, AGT-02)
3. Application workspace : en-tête, chat, panneau fichiers, terminal, états d'enregistrement. Store qui publie vers le serveur avec bail et reprise.
4. Tours et pas côté serveur, boucle de tour côté navigateur, outils du noyau.
5. Arrêt, plantage du Worker, tour interrompu à la reconnexion. (AGT-03)
6. Skills et instructions. (SKL-01, SKL-02, SKL-03)
7. Compaction native et repli. (CTX-01, CTX-03)

Terminé quand AC-06 passe pour `write_file` et la redirection shell, et qu'un tour complet contre le faux fournisseur écrit un fichier retrouvé après rechargement.

### Phase 4 : extensions

1. Interactions persistantes et rendu de secours. (EXT-04)
2. Paquets d'extension, installation, approbation, activation par rôle. (EXT-01)
3. Hôte d'iframes, protocole médié, SDK Web. (EXT-02, EXT-03)
4. Extensions QCM, formulaire et diagramme. (EXT-05, AC-08)
5. Point d'extension de compaction. (CTX-02, AC-07)
6. Contrat protobuf, SDK Go, superviseur, isolation. (SRV-01, SRV-02, SRV-03, SRV-05)
7. Autorisation par appel, confirmation humaine, annulation, incidents. (SRV-04, SRV-06, SRV-07, AC-09, AC-11)
8. Plugin `documents.render_pdf`, enregistrement du PDF par la couche de mutation. (SRV-08, AC-10, troisième cas d'AC-06)
9. Exemple d'un quatrième bloc et d'un second outil construits hors du noyau. (AC-12)
10. Pages d'administration : extensions, plugins, outils par rôle, journal d'audit.

Terminé quand les critères AC-07 à AC-12 passent.

### Phase 5 : préproduction

1. Recette de bout en bout du parcours CSV avec Playwright, deux contextes de navigateur. (AC-13)
2. Revue de sécurité : en-têtes, CSP, échappement des contenus, isolation des plugins sur la plateforme cible.
3. Accessibilité WCAG 2.2 AA du parcours principal : clavier, focus, annonces d'erreur, alternative textuelle des diagrammes.
4. Mesures : démarrage du Worker, ouverture d'un workspace, publication, latence du relais et des plugins.
5. Vue étroite : chat, fichiers et terminal en vues distinctes.
6. Documentation d'exploitation, de sauvegarde et des deux SDK.

#### Mesures relevées

`make measure` relance les mesures du serveur. Elles tournent sur SQLite et un dossier local, avec un faux modèle qui répond aussitôt, donc l'étape mesure ce que le relais ajoute. Ce sont des repères à comparer d'un changement à l'autre, relevés sur un poste de développement.

| Opération | Médiane | p95 |
|---|---|---|
| Publication de 10 fichiers de 10 Kio, objets et lot | 6,8 ms | 7,6 ms |
| Publication d'un fichier de 1 Kio | 1,8 ms | 2,4 ms |
| Début de tour et une étape par le relais | 3,4 ms | 4,4 ms |
| Session de 80 messages | 1,5 ms | 2,5 ms |
| Manifeste de 11 fichiers | 0,4 ms | 0,7 ms |
| Appel de plugin `text.word_count` | 2,0 ms | 2,8 ms |
| Appel de plugin `documents.render_pdf`, une page | 14,5 ms | 16,8 ms |

Dans le navigateur (Chromium, même poste, `LIGHTNESS_MEASURE=1 npx playwright test measure` dans `web/`), sur dix rechargements d'un workspace : la page affiche son état enregistré en 148 ms (médiane, 151 ms au plus) et le shell du Worker a répondu à une première commande 184 ms après le rechargement (191 ms au plus). Le module WebAssembly vient alors du cache du navigateur.

#### Décisions prises pendant la phase 5

- Un plugin ne reçoit que ses arguments validés. Le SDK prévoit des pièces jointes, le noyau n'en transmet aucune en V1.
- Il n'y a pas de commande `migrate`. Le schéma migre à l'ouverture de la base, par toutes les commandes. Un binaire plus récent que celui qui sert l'instance la migre donc aussi : la documentation le dit.
- Une connexion refusée va au journal d'audit avec le fournisseur d'identité et le motif, sans l'adresse email.
- Le corps d'un formulaire de page est borné à 9 Mio avant toute lecture, que le jeton voyage dans le corps ou dans un en-tête. HSTS ne part qu'en HTTPS.
- Les pages déclarent une icône vide tant que le projet n'en a pas, pour que le navigateur ne demande pas `/favicon.ico`.

#### Après la phase 5 : module compilé avec Go

Le module WebAssembly est compilé par Go et non plus par TinyGo, comme celui de hardness depuis sa version 0.3.0. TinyGo donne à chaque goroutine une pile de taille fixe et ne voit pas son débordement. Un script qui imbrique 700 blocs dans un étage de tube ne rendait jamais la main, sans que le délai du script l'arrête. Compilé par Go, le même script répond. Depuis hardness v0.3.2, l'analyseur refuse en plus tout script imbriqué sur plus de 256 niveaux, avec un message, et un débordement de pile du moteur marque le module comme planté au lieu de le laisser bloqué. `web/test/shell.test.ts` vérifie les deux cas, 200 niveaux exécutés et 700 refusés.

Mesures du 13 décembre 2026, sur un poste de développement :

| Mesure | TinyGo | Go |
|---|---|---|
| Taille du module | 2,7 Mo | 8,2 Mo |
| Taille en brotli | 0,66 Mo | 1,58 Mo |
| `echo` dans Node | 3,0 ms | 0,1 ms |
| Tri de 100 000 lignes dans Node | 378 ms | 503 ms |
| Page du workspace affichée, Chromium, rechargement | 294 ms | 384 ms |
| Première commande du shell, depuis le rechargement | 365 ms | 491 ms |

Le serveur envoie le module sans compression : un proxy en amont doit s'en charger, ou le serveur devra servir une copie compressée.

### Phase 6 : serveurs MCP et outils dans le shell

Cette phase répond à un besoin apparu après la V1 : brancher des services existants sans écrire un plugin pour chacun. Elle s'appuie sur la section 2.13.

1. Outils serveur dans le shell, pour les plugins existants : endpoint `shell-calls`, commande hôte, arguments depuis le schéma, `--help`, limite par script. `server_tools_shell` prend effet.
2. Catalogue des serveurs MCP : modèle, migrations, page `/admin/mcp`, garde de sortie réseau et `LIGHTNESS_MCP_ALLOWED_HOSTS`.
3. Client MCP et découverte : instantané des outils, empreinte, suspension et approbation d'un changement.
4. Invocation : conversion du résultat, classement des effets, confirmation, annulation, état inconnu, audit, fichier produit.
5. Modes `none` et `static`, gabarits d'en-têtes, arguments imposés.
6. Mode `assertion` : clé de signature, JWT par appel, `/.well-known/jwks.json`, rotation.
7. Modes `user_key` et `oauth_user` : page « Mes connexions », liaison du compte, renouvellement, `reauth_required`.
8. Exposition des outils MCP classés `read` au shell.
9. Faux serveur MCP dans `internal/devserver`, tests navigateur, `docs/mcp.md` pour l'administrateur et pour qui écrit un serveur MCP.

Terminé quand ces critères passent. Ils prolongent ceux de la spécification sans en faire partie.

| Critère | Test |
|---|---|
| M-01 Ajout | Un administrateur ajoute le faux serveur, approuve ses outils, autorise un rôle. L'agent de ce rôle appelle l'outil, un autre rôle est refusé par appel direct |
| M-02 Révocation | Outil retiré de la politique : l'appel suivant est refusé et le faux serveur ne reçoit rien |
| M-03 Identité | Le faux serveur enregistre ce qu'il reçoit : une assertion valide pour le bon utilisateur et le bon workspace, jamais le cookie ni le jeton de connexion |
| M-04 Argument imposé | Le modèle fournit un autre `workspace_id` : le serveur MCP reçoit celui du workspace courant |
| M-05 Changement de définition | Le faux serveur change la description d'un outil : l'outil est suspendu jusqu'à l'approbation |
| M-06 Sortie réseau | Une URL vers une adresse privée ou une redirection vers une autre origine est refusée |
| M-07 Shell | `crm search --q x \| grep y` fonctionne dans le terminal. Un outil non classé `read` est refusé dans le shell |
| M-08 Arrêt | `Stop` pendant un appel lent à effet extérieur : requête annulée, « État de l'action externe inconnu » |
| M-09 Jeton utilisateur | Jeton expiré non renouvelable : `reauth_required`, sans repli sur un autre mode |
| M-10 Clé personnelle | Chaque utilisateur envoie sa propre clé. Sans clé, les outils ne sont pas proposés et la commande du shell nomme « Mes connexions ». Une clé refusée donne `reauth_required` |
| M-11 Liaison OAuth | PKCE et `resource` vérifiés, `state` à usage unique et lié à la session, adresse de retour tirée de la configuration, renouvellement unique sous verrou |

#### Livré

Les étapes 1 à 5 et 7 à 9 sont livrées. Reste l'étape 6 (mode `assertion`, `LIGHTNESS_MCP_SIGNING_KEY_REF`, `/.well-known/jwks.json`), donc le critère M-03. Le modèle garde la valeur `assertion`, que la page d'administration ne propose pas et que la déclaration refuse.

- Code : `internal/core/model/mcp.go`, `internal/core/service/mcp.go`, `mcp_template.go` et `shell.go`, `internal/mcp` (client go-sdk), `internal/adapter/gorm/mcp.go`, `internal/http/mcp.go`, `internal/http/view/mcp.templ`, `internal/sandbox` (limite par script, noms de commandes pris). Documentation : `docs/mcp.md`.
- Écarts : l'endpoint porte la commande dans le chemin (`shell-calls/{commande}`) et `GET shell-calls/` liste les commandes. La limite `shell_tool_calls` est appliquée par le module du shell, dans le Worker ; le serveur vérifie à chaque appel le droit, l'effet `read`, l'approbation et le workspace, mais ne compte pas les appels d'un script. Chaque opération MCP ouvre une connexion (`initialize`, puis l'appel), sans réutilisation.
- Étape 7 : `internal/core/service/mcp_personal.go`, `internal/adapter/oauthflow` (flux partagé avec le mode jeton utilisateur des fournisseurs LLM), `internal/http/connections.go`, `internal/http/view/connections.templ`, table `mcp_credentials` (version de schéma des sauvegardes 5). Faux serveur d'autorisation dans `internal/testkit/oauth.go`, serveurs « notes » (`user_key`) et « forge » (`oauth_user`) dans `internal/devserver`.
- Écarts de l'étape 7 : l'état d'une liaison en cours vit en mémoire, 10 minutes, ce qui suppose une seule instance ou une affinité de session. Le renouvellement n'envoie pas `resource`. La commande d'un serveur personnel reste listée dans le shell sans clé, pour que son erreur nomme « Mes connexions ».
- Vérifié contre une instance amx réelle (`TestMCP_RealAMX`, lancé à la main) : liste des cinq outils, `amx search --query … | grep title` dans le shell.

| Critère | Test |
|---|---|
| M-01 Ajout | `TestM01_AddServerApproveAllow` ; navigateur : `mcp.spec.ts` |
| M-02 Révocation | `TestM02_Revocation` |
| M-04 Argument imposé | `TestM04_ImposedArgument`, `TestModelSchemaHidesImposed` |
| M-05 Changement de définition | `TestM05_DefinitionChange` : outil suspendu ni proposé ni appelable, empreinte périmée refusée |
| M-06 Sortie réseau | `TestM06_NetworkGuard`, `TestMCP_DeclarationRules` |
| M-07 Shell | `TestM07_Shell`, `TestM07_ShellPipe`, `TestShellArguments`, `TestToolHelp`, `TestHostCallsPerScript` ; navigateur : `mcp.spec.ts` |
| M-08 Arrêt | `TestM08_StopDuringExternalCall` |
| Secret jamais montré | `TestMCP_SecretNeverShown` : page, message, erreur d'actualisation, audit, journaux, sortie d'erreur du shell |
| M-09 Jeton utilisateur | `TestM09_OAuthUser` (jeton expiré sans jeton de renouvellement, renouvellement refusé), `TestMCPPersonal_OAuthRenewal` |
| M-10 Clé personnelle | `TestMCP_UserKey`, `TestMCP_PersonalDeclarationRules`, `TestMCPPersonal_UserKeyIsolation` ; navigateur : `connections.spec.ts` |
| M-11 Liaison OAuth | `TestM09_OAuthUser` (PKCE, `resource`, `state` rejoué ou d'une autre session, en-tête `Host` forgé), `TestMCPPersonal_OAuthRenewal` ; navigateur : `connections.spec.ts` |
| Sans clé de chiffrement | `TestMCP_PersonalWithoutEncryptionKey` |

#### Hors périmètre de la phase 6

- Le transport stdio, les ressources, les prompts, le sampling et l'élicitation de MCP.
- L'intégration d'eskiss. Ce n'est pas un serveur MCP mais une CLI, et `eskiss use` écrit dans le projet. Elle passerait par un plugin dédié et une extension de prévisualisation, à planifier à part.
- La découverte automatique du serveur d'autorisation en mode `oauth_user`.

#### Décisions à confirmer

1. L'administrateur déclare les serveurs MCP dans l'interface. L'opérateur ne garde que les secrets et la liste des hôtes internes admis.
2. Un outil non classé demande une confirmation à chaque appel.
3. Le shell ne reçoit que les outils classés `read`.
4. L'assertion est un JWT signé en Ed25519, valable 60 s, avec l'email de l'utilisateur. Un serveur qui n'a pas besoin de l'email peut être configuré pour ne recevoir que `sub`.

### Phase 7 : extensions par défaut

Trois extensions livrées avec `lightness` : un afficheur de PDF, un afficheur de pages HTML et une mémoire de l'agent. Elles n'utilisent que le SDK public. Le noyau gagne quatre mécanismes pour les rendre possibles.

#### Ce que le noyau ajoute

- **Afficheurs de fichiers.** Contribution `viewers` et capacité du même nom. Un afficheur déclare un identifiant, un titre et les suffixes de fichiers qu'il ouvre (`.pdf`). Quand un fichier ouvert dans l'éditeur correspond à l'afficheur d'une extension active, l'onglet montre le cadre de l'extension. Pour un fichier texte, un bouton bascule entre « Aperçu » et « Source ». Le cadre s'ouvre en mode `viewer`, avec le chemin du fichier dans son contexte, et remplit la zone de l'éditeur. L'hôte lui envoie l'événement `file` chaque fois que ce fichier change ou qu'une révision est publiée. Si plusieurs extensions ouvrent le même suffixe, la priorité décide.
- **Lecture binaire.** Requête `files.readBytes`, sous la capacité `files.read`. Elle rend le contenu en base64, 16 Mio au plus.
- **Aperçu servi par le serveur.** Capacité `preview` et requête `files.preview`, qui rend une adresse `/preview/<jeton>/<chemin>`. Le serveur y sert les fichiers de la dernière révision publiée du workspace, donc les liens relatifs d'une page (feuilles de style, images, scripts, autres pages) fonctionnent sans rien réécrire.
  - Le jeton est aléatoire, lié à l'utilisateur et au workspace, valable une heure et gardé en mémoire du serveur. Chaque requête revérifie les droits de l'utilisateur sur le workspace.
  - Les fichiers partent avec `Content-Security-Policy: sandbox allow-scripts; default-src 'self' 'unsafe-inline' data: blob:; connect-src 'none'; form-action 'none'`. La page tourne donc sans origine, sans cookie, et ses scripts ne peuvent appeler aucun réseau.
  - Les fichiers d'une extension qui a la capacité `preview` sont servis avec `frame-src 'self'` en plus. Le cadre de l'aperçu ne peut alors pas naviguer hors de l'instance, ce qui ferme la sortie de données par une redirection.
- **Contexte de l'agent.** Capacité `context` et deux contributions. `instructions` est un texte fixe du manifeste, 4 000 caractères au plus. `context_files` liste des fichiers du workspace, 16 Kio chacun au plus. Le serveur ajoute les deux aux instructions de l'agent, après `AGENTS.md`, pour les personnes chez qui l'extension est active. Ce texte guide l'agent sans lui donner de droit, comme un skill.

#### Les trois extensions

- **`pdf`.** Afficheur des `.pdf`, avec `pdf.js` embarqué dans le paquet (licence Apache 2.0). Pages rendues à la demande, navigation, zoom, texte sélectionnable. Sous la politique des extensions, `pdf.js` tourne sans Worker ni réseau : les polices non embarquées dans un document retombent sur celles du système.
- **`html`.** Afficheur des `.html` et `.htm`. Il demande une adresse d'aperçu, l'ouvre dans un cadre `sandbox="allow-scripts"`, et le recharge à chaque révision publiée. Barre d'outils : recharger, largeur de bureau ou de mobile. Les scripts de la page s'exécutent.
- **`memory`.** La mémoire vit dans les fichiers du workspace : `MEMORY.md`, une ligne par souvenir, et `memory/<nom>.md`, un fichier par souvenir avec un en-tête (nom, description, type). L'extension déclare `MEMORY.md` en fichier de contexte et ses règles d'usage en instructions. L'agent écrit les souvenirs lui-même, avec ses outils de fichiers, sous la garde *write after read*. L'extension lui donne un outil `memory_recall`, qui classe les souvenirs par pertinence pour une requête et rend le contenu des meilleurs. Un panneau liste les souvenirs pour l'utilisateur.

#### Étapes

1. Noyau : contribution `viewers`, mode `viewer`, événement `file`, lecture binaire. SDK et documentation.
2. Noyau : jetons et route d'aperçu, capacité `preview`, politique de contenu.
3. Noyau : capacité `context`, instructions et fichiers de contexte dans le prompt.
4. Extensions `pdf`, `html` et `memory`, construites par `make extensions`.
5. Tests : service et HTTP pour l'aperçu et le contexte, tests navigateur pour les trois extensions, audit axe.

Phase terminée : les critères ci-dessous passent, dans `internal/http/phase7_test.go`, `internal/core/service/preview_test.go` et `web/e2e/defaults.spec.ts`.

| Critère | Test |
|---|---|
| X-01 PDF | Un PDF importé s'affiche dans l'onglet, page par page, sans requête réseau |
| X-02 HTML | Une page qui charge une feuille de style, une image et un script du workspace s'affiche complète, et se met à jour après une modification par l'agent |
| X-03 Isolation de l'aperçu | La page ne lit ni cookie ni document parent, `fetch` échoue, une navigation hors de l'instance est bloquée, un jeton d'un autre utilisateur ou expiré est refusé |
| X-04 Mémoire | Le contenu de `MEMORY.md` figure dans les instructions envoyées au modèle. `memory_recall` rend le souvenir pertinent avant les autres |
| X-05 Droits | Sans la capacité `preview`, `context` ou `viewers`, la requête ou la contribution est refusée |

#### Décisions prises

- La page HTML affichée exécute ses scripts. La politique de contenu et le cadre sans origine bornent ce qu'ils peuvent faire.
- L'aperçu montre la dernière révision publiée, pas les modifications en cours dans le navigateur. La publication suit chaque écriture, donc l'écart est court.
- L'agent choisit lui-même les souvenirs à charger, à partir de l'index et de `memory_recall`. Aucun appel de modèle ne s'ajoute.
- L'aperçu ne porte pas `frame-ancestors`. Son parent est le cadre de l'extension, qui n'a pas d'origine, et aucune valeur de `frame-ancestors` n'accepte un tel parent. Le jeton reste le seul moyen d'atteindre une adresse d'aperçu, et `sandbox` s'applique quel que soit le cadre qui l'ouvre.
- Les panneaux d'une extension qui lit les fichiers reçoivent l'événement `files` à chaque révision publiée. Le panneau de la mémoire s'en sert pour suivre ce que l'agent écrit.
- Les trois extensions sont actives par défaut. Le binaire les embarque, le serveur les installe et les approuve au démarrage, et un rôle les utilise sans les nommer dans sa politique. L'administrateur les retire en les désactivant, par une interdiction dans une politique, ou avec `LIGHTNESS_DEFAULT_EXTENSIONS=false`.

### Phase 8 : emplacements de stockage personnels

Un utilisateur déclare son propre stockage distant et choisit, à la création d'un workspace, entre les emplacements proposés par l'administrateur et les siens.

#### Ce qui change

- Un emplacement personnel est une ligne de `storage_locations` avec un propriétaire (`OwnerID`). Les emplacements de l'administrateur n'en ont pas. `ListStorages` ne rend que ceux de l'administrateur, `ListUserStorages` ceux d'un utilisateur. Tous les chemins qui ouvrent un stockage (lecture, publication, blobs, aperçu, suppression, `backup`, `restore`, `verify`) passent par la même fabrique, qui reçoit la ligne entière et sait donc l'ouvrir.
- Page `/storages`, « Mes emplacements », liée depuis la barre d'activité et le formulaire de création : créer, modifier, lancer le diagnostic, activer ou désactiver, supprimer. Types `s3` et `webdav` seulement, HTTPS obligatoire, 10 emplacements au plus par utilisateur.
- Les secrets saisis sont chiffrés par `secret.Sealer` : AES-GCM sous la clé de `LIGHTNESS_TOKEN_ENCRYPTION_KEY_REF`, le mécanisme des jetons LLM, que `UserTokens` utilise désormais aussi. Ils ne reviennent jamais au navigateur. Un champ laissé vide garde la valeur chiffrée. Sans clé, la fonction est indisponible et la page le dit.
- Une connexion d'un emplacement personnel passe par `netguard.Guard` : résolution du nom à chaque connexion, refus de toute adresse non publique, connexion à l'adresse vérifiée, nouvelle vérification par le `Control` du dialer, pas de proxy, HTTPS seulement, redirection suivie dans la même origine seulement. `LIGHTNESS_USER_STORAGE_ALLOWED_HOSTS` admet des hôtes internes précis. Les emplacements de l'administrateur ne passent pas par la garde.
- Audit : `storage.personal.save`, `storage.personal.delete`, `storage.personal.diagnose`, avec l'identifiant de l'emplacement pour cible.

#### Décisions prises

- Le droit est un identifiant réservé, `@personal`, dans la famille `storages`, et non un booléen de `PolicyDocument`. Il reprend tel quel l'ordre d'évaluation, les motifs de refus et la référence de la règle (POL-02), l'interdiction d'instance, le brouillon et la publication, et une case du formulaire de politique. Un booléen aurait demandé un sens propre pour la politique d'instance, qui ne fait qu'interdire. `*` ne couvre pas `@personal` : un rôle qui autorisait tous les emplacements n'obtient pas ce droit en silence.
- L'identifiant d'un emplacement personnel dans une politique est sans effet. Seul `@personal` compte, et seulement pour le propriétaire. L'emplacement d'un autre reçoit la réponse d'un emplacement inexistant, y compris pour un rôle qui autorise `*`.
- Droit retiré : un workspace sur un emplacement personnel se ferme comme sur un emplacement de l'administrateur retiré de la politique. `Get` refuse avec la décision de la politique (403 `forbidden` dans l'API, message sur la page d'accueil), le workspace reste dans la liste, sa suppression reste possible. L'utilisateur garde aussi la main pour désactiver ou supprimer ses emplacements.
- La clé d'accès S3 est traitée comme un secret, comme dans le formulaire de l'administrateur : chiffrée, jamais renvoyée.
- L'administrateur ne voit pas les emplacements personnels. Aucune page ne les montrait naturellement, donc il n'y a pas de compte par utilisateur. Il en voit seulement l'identifiant dans le journal d'audit et dans les nettoyages en échec.
- La version de schéma des sauvegardes passe à 4.
- Comme pour un emplacement de l'administrateur, la création d'un workspace vide sur un service injoignable réussit. Seules les écritures échouent, et rien n'atteint le service refusé.
- `backup` ne lit jamais un emplacement personnel. L'archive garde la ligne de l'emplacement, avec ses secrets toujours chiffrés, et aucun de ses fichiers, qui restent sur le service de l'utilisateur. La commande liste les workspaces concernés. `restore` recharge les lignes sans ouvrir l'emplacement, donc sans sa clé ni son service. `verify` contrôle les fichiers chez l'utilisateur et range ses constats dans une section à part, qui ne change pas le code de sortie. Un workspace qui pointe vers l'emplacement personnel d'un autre est signalé parmi les problèmes de l'instance et jamais lu.

#### Décisions à confirmer

1. Tranché : la sauvegarde saute les fichiers des emplacements personnels. Un service d'utilisateur injoignable ou une clé perdue ne bloquent donc ni la sauvegarde ni la restauration de l'instance. La sauvegarde de ces fichiers revient à leur propriétaire.
2. La limite de 10 compte aussi les emplacements désactivés.
3. « Mes emplacements » figure dans la barre d'activité de tout le monde. Sans le droit, la page le dit et ne garde que la désactivation et la suppression.
4. Les entrées d'audit des emplacements personnels sont visibles de l'administrateur, sans réglage ni secret.

#### Critères

Phase terminée : les critères ci-dessous passent, dans `internal/http/phase8_test.go`, `internal/core/service/storages_test.go`, `internal/adapter/netguard/netguard_test.go`, `internal/adapter/secret/sealer_test.go`, `internal/core/policy/policy_test.go`, `internal/backup/personal_test.go` et `web/e2e/storages.spec.ts`.

| Critère | Test |
|---|---|
| P-01 Emplacement personnel | `TestP01_PersonalLocation` : création, diagnostic, secret absent de la page, champ vide qui garde le secret, deux groupes au choix, workspace publié et relu sur WebDAV, audit. `TestPersonalStorages_S3`, `TestPersonalStorages_OwnerUsesTheirLocation`. Navigateur : `storages.spec.ts` |
| P-02 Propriété | `TestP02_Ownership` et `TestPersonalStorages_OthersSeeNothing` : un autre utilisateur et l'administrateur reçoivent 404, l'emplacement d'autrui reçoit la réponse d'un emplacement inexistant |
| P-03 Droit | `TestP03_Right` et `TestPersonalStorages_RightWithdrawn` : rôle sans `@personal`, interdiction d'instance, même réponse que pour un emplacement de l'administrateur retiré. `TestEvaluate_PersonalStoragesNeedTheirName` : `*` ne donne pas le droit |
| P-04 Clé absente | `TestP04_NoEncryptionKey`, `TestPersonalStorages_WithoutEncryptionKey` |
| P-05 Sortie réseau | `TestP05_NetworkGuard`, `TestPersonalStorages_NetworkGuard` : adresse de bouclage refusée à la connexion, sans requête reçue. `TestGuard` : nom résolu vers une adresse privée, redirection vers une autre origine, rebinding simulé, hôte admis par la liste, HTTPS exigé. `TestCheck`, `TestControl` |
| P-06 Limite | `TestP06_Limit`, `TestPersonalStorages_Limit` |
| P-07 Secrets | `TestPersonalStorages_SecretsAreSealed`, `TestSealer` : chiffré au repos, absent de la ligne. `TestP01` et `TestP05` : absent des journaux, de l'audit et des messages |
| P-08 Aperçu et sauvegarde | `TestPersonalStorages_Preview` : aperçu servi depuis l'emplacement personnel, refusé après le retrait du droit. `TestPersonalLocation` : archive sans secret en clair ni fichier personnel, sauvegarde et restauration sans la clé, vérification |

### Phase 9 : commandes de la conversation

Un message qui commence par « / » suivi d'un nom connu lance une commande au lieu de partir vers l'agent. La saisie propose les commandes dès le « / ».

#### Ce qui change

- Trois commandes de base. `/reset` fait oublier la conversation à l'agent : l'historique reste stocké et affiché, une marque montre où l'oubli a eu lieu, et les versions lues par l'agent sont oubliées aussi, donc il relit avant d'écrire. `/compact` fait écrire tout de suite par le modèle du workspace un résumé de la conversation, qui remplace les messages dans ce que voit l'agent. `/help` liste les commandes.
- `/reset` et `/compact` sont des compactions marquées `Command` : un oubli est une compaction de stratégie `reset` au résumé vide. Le noyau n'a pas de second mécanisme pour décider de ce que voit le modèle. La session rend la liste des marques, `marks`.
- Les commandes attendent la fin du tour en cours (409 `turn_in_progress`). Sans rien à oublier ni à résumer, elles répondent 422 `nothing_to_do`.
- Trois autres sources de commandes : les commandes-modèles (un fichier Markdown dont le texte part vers l'agent, avec les arguments), les commandes des plugins serveur et celles des extensions Web, traitées dans leur cadre. Un nom déjà pris est ignoré : une commande de base ne se remplace pas.
- Une commande-modèle est un fichier `commands/<nom>.md` : un en-tête YAML facultatif (`description`, `argument-hint`), puis le texte envoyé à l'agent, avec les arguments à la place de `$ARGUMENTS`. Elle vient du dossier des définitions (famille `commands`, activée sur `/admin/commands`) ou des fichiers du workspace, qui passent en premier. Le serveur fait l'expansion : la page envoie le texte tapé avec `command: true`, le message garde ce texte dans `Command` et le texte envoyé dans `Content`. La liste se recharge quand un fichier `commands/` du workspace change.
- Une extension déclare ses commandes dans `contributions.commands` (`name`, `description`, `hint`) avec la capacité `commands`, 16 au plus, et y répond dans son cadre caché par `onCommand(name, handler)`. La réponse `{ notice }` s'affiche, `{ prompt }` part vers l'agent comme le message de l'utilisateur. L'extension `memory` propose `/remember <fait>`.
- Un outil de plugin devient aussi une commande par le champ `command` de `Tool` dans le contrat (`name`, `description`, `hint`, `argument`, `prompt`), ajouté à la version 1 sans la changer. La commande suit le droit de son outil dans `server_tools_agent`, et un outil à effet externe demande une destination approuvée. Avec `prompt`, le texte rendu part vers l'agent comme le message de l'utilisateur ; sans, il s'affiche à l'utilisateur seul (`POST /api/workspaces/{id}/commands/{name}`). L'outil tourne quand aucun tour n'est ouvert, après les contrôles qui refuseraient le tour (modèle, droits), et le journal d'audit garde chaque appel (`command.run`). Il tourne dans la requête qui démarre le tour : une commande longue fait attendre l'onglet, ce qui reste acceptable pour des outils de quelques secondes. L'ordre de priorité devient : commandes de base, du workspace, du dossier des définitions, des plugins, puis des extensions.
- « // » au début d'un message l'envoie tel quel, sans la première barre. Un chemin comme `/home/user/a.md` n'est pas une commande.
- Un message de l'utilisateur se modifie et se renvoie (`rewind` dans `POST /turns`, le numéro du message remplacé). En une transaction sous le verrou du workspace, le serveur retire ce message et tout ce qui suit (messages, tours, demandes, compactions qui les couvrent), oublie les lectures de l'agent, puis ouvre le tour. Les fichiers restent tels qu'ils sont. Un message modifié peut être une commande que le serveur développe, pas une commande de l'onglet.
- Pendant un pas, le fil montre le raisonnement du modèle quand il en donne un, et l'outil qu'il prépare avec la taille de ses arguments. Avant, un modèle qui réfléchit ou qui écrit un gros fichier laissait le fil immobile plusieurs minutes. Un flux muet plus de 2 minutes arrête le tour. Un refus du fournisseur avant tout envoi (429, 5xx ou connexion coupée) est retenté jusqu'à 4 fois, après 2, 4, 8 puis 16 secondes à un cinquième près, et le fil dit chaque nouvel essai. L'erreur d'un tour garde le statut HTTP du fournisseur, avec sa signification : les journaux ne survivent pas à un déploiement. Le corps de la réponse reste dans les journaux, car il peut citer la requête.
- Le proxy de Dokku répond 504 à une requête restée muette 60 secondes. Un pas n'envoyait ses en-têtes qu'au premier mot du modèle : un modèle qui réfléchit plus d'une minute faisait échouer le pas. Un commentaire SSE part maintenant toutes les 15 secondes. Le premier ouvre le flux, si bien qu'un pas refusé d'emblée garde son statut HTTP. L'onglet renvoie aussi, sur une coupure réseau ou un 502, 503 ou 504, les requêtes qu'un second envoi ne double pas : les lectures, le pas, les résultats d'outils et les commits, que le serveur rejoue, les blobs, adressés par leur empreinte, et l'état de l'agent. Il fait jusqu'à 4 essais, après 1, 2, 4 puis 8 secondes. Démarrer un tour ou lancer une action confirmée par l'utilisateur ne sont jamais renvoyés. Un outil serveur sans confirmation l'est : le serveur rend le résultat déjà enregistré.
- Un pas appartient à son tour, pas à la requête qui l'a demandé. Un téléphone qui se met en veille coupe la connexion : le serveur abandonnait la réponse, et la page repartait de zéro à chaque réveil. Le pas continue maintenant sans la page, 15 minutes au plus, et la page qui revient le suit depuis son début ou reçoit la réponse déjà enregistrée. Elle dit pour cela la dernière réponse qu'elle a (`after`) et son nom (`holder`). Une page qui s'ouvre reprend un tour dont la réponse n'est arrivée nulle part, et l'ancienne page est refusée. Si la réponse a été reçue, un outil a pu commencer dans la page disparue : le tour est interrompu, comme avant. « Arrêter » coupe toujours le pas. Un arrêt du serveur le coupe aussi, et la page le redemande.
- L'explorateur de fichiers montre les dossiers repliés et cache les fichiers dont le nom commence par un point, avec un bouton pour les afficher. Un fichier qui s'ouvre déplie ses dossiers. L'état se garde par workspace dans le `localStorage`.
- La suppression d'un workspace, déjà possible dans ses paramètres, s'atteint aussi depuis sa carte sur la page d'accueil et depuis le bouton « Paramètres » de l'en-tête.

### Phase 10 : rendu et vision

L'agent prend des captures d'écran d'une page HTML ou d'une page de PDF du workspace, et l'extension `design` produit des PDF à partir d'une page HTML. Un modèle qui accepte les images voit ces captures.

#### Choix

- Le rendu passe par un service Gotenberg séparé, que le serveur appelle. Chromium tourne hors du conteneur de lightness, sans accès à ses données, et l'image de lightness ne grossit pas. Sans service configuré (`LIGHTNESS_RENDER_URL` vide), la capacité est absente et les outils le disent.
- Gotenberg charge la page par l'adresse de l'aperçu, `/preview/<jeton>/<chemin>`, sur le réseau interne (`LIGHTNESS_RENDER_CALLBACK_URL`). Les liens relatifs, feuilles de style et images, marchent sans réécriture. Le jeton est émis pour le seul rendu, une fois un créneau obtenu, et révoqué à la fin ; il expire au plus tard 30 secondes après le délai du rendu. Deux rendus au plus par personne, quatre pour l'instance. L'onglet n'expire pas l'appel d'un outil tant que son cadre attend un rendu, jusqu'à 3 minutes. Gotenberg n'atteint que cette adresse : sa liste d'autorisation ne nomme qu'elle.
- Une page de PDF ne passe pas par Gotenberg : l'extension `design` la dessine dans son cadre avec pdf.js, qu'elle embarque comme l'extension `pdf`, et écrit le PNG par `files.writeBytes`. Le dessin prend l'intention « print » : celle de l'écran attend `requestAnimationFrame`, que Chromium ne déclenche pas dans le cadre caché des outils.
- Nouvelle capacité d'extension `render` : `render.screenshot` (chemin, largeur, hauteur, page entière, page du PDF) et `render.pdf` (chemin, format, orientation). L'application publie d'abord les changements en attente, pour que le rendu voie la page telle que l'agent l'a écrite, puis écrit le résultat dans le workspace avec l'acteur `plugin`.
- Le résultat d'un outil d'extension peut nommer des images du workspace (`images`, 4 au plus, PNG, JPEG ou WebP, 5 Mio chacune). Le serveur garde leur chemin et leur empreinte sur le message.
- Un modèle porte un drapeau « accepte les images », et un fournisseur qui découvre ses modèles le porte pour eux. Pour un tel modèle, la composition attache les images au résultat de l'outil, lues dans le stockage par leur empreinte, même quand la révision courante ne les a plus ; le fournisseur compatible OpenAI de genai les envoie dans un message de l'utilisateur qui suit les résultats, la forme que ces API acceptent. Une sauvegarde emporte ces images avec la conversation. Seules les 4 dernières images de la conversation partent, les plus anciennes sont remplacées par leur chemin. Un modèle sans le drapeau reçoit le chemin et une note : il ne voit pas l'image.
- L'extension `design` gagne `design_screenshot` et `design_pdf`.

#### Étapes

1. Vision : drapeau des modèles et des fournisseurs, images des résultats d'outils, composition.
2. Rendu : service Gotenberg, jetons de rendu, route `POST /api/workspaces/{id}/render`, capacité `render` dans l'hôte des extensions.
3. Outils de `design`, documentation, déploiement de Gotenberg à côté de l'instance.

### Phase 11 : bases de connaissances

Retirée en phase 13. Cette section décrit ce que lightness 0.19 livrait.

Un administrateur ou un utilisateur crée des bases de connaissances, à partir de fichiers qu'il dépose ou d'un workspace. L'agent y cherche des passages et lit les sections utiles. Le moteur est amoxtli, la bibliothèque d'amx, embarquée dans le serveur.

#### Choix

- Les bases font partie du noyau, sans être une extension Web. Une extension tourne dans l'onglet, sans réseau ni état durable, alors qu'une base s'indexe en tâche de fond, garde son index entre deux sessions et sert plusieurs personnes. Un plugin serveur n'a ni dossier durable ni accès aux workspaces. Brancher amx comme serveur MCP marche déjà pour une base d'administrateur alimentée par dépôt, mais sans bases personnelles, sans workspace comme source et sans les politiques de Lightness.
- Une base est une ligne de `knowledge_bases` avec un propriétaire, comme `storage_locations` : sans propriétaire, c'est une base de l'administrateur (page `/admin/knowledge`), sinon une base personnelle (page `/knowledge`, « Mes bases »). Le droit vient d'une famille `knowledge` des politiques. Une base de l'administrateur s'y nomme par son identifiant. Une base personnelle demande l'identifiant réservé `@personal`, que `*` ne couvre pas, et ne sert que son propriétaire. Un autre utilisateur, administrateur compris, reçoit la réponse d'une base inexistante.
- Une base a des sources, de deux sortes.
  - Fichiers déposés. Les originaux sont rangés par empreinte dans un emplacement de stockage, sous `kb/<id>/objects/<sha256>`, par les connecteurs existants.
  - Workspace. La source nomme un workspace du propriétaire de la base, un dossier facultatif et les suffixes retenus. Elle indexe une révision publiée et retient son identifiant. Le manifeste donne l'empreinte de chaque fichier : une synchronisation n'indexe que les empreintes nouvelles et retire celles qui ont disparu. Elle part 30 secondes après la dernière publication du workspace, et un bouton « Synchroniser » la lance à la main.
- Un document de la base est un couple chemin et empreinte, indexé dans amoxtli sous sa propre source, dans la collection de la base. Comme dans amx, un document en cours d'indexation ou remplacé est dans le moteur sans être lisible : le catalogue de Lightness désigne la version publiée.
- Les indexations sont des tâches persistées, avec un nombre de tâches simultanées (`LIGHTNESS_KNOWLEDGE_WORKERS`, 1 par défaut) et une durée maximale. Au redémarrage, une tâche interrompue est rejouée après le retrait de ses entrées partielles. La suppression d'une base ou d'un document est immédiate dans le catalogue, et la purge des fichiers et de l'index suit.
- Formats de la V1 : Markdown, texte et PDF. Le PDF passe par `pdftotext`, comme dans amx, ce qui ajoute `poppler-utils` à l'image. Les images, décrites par un modèle de vision, viendront plus tard.
- L'index vit sur le disque du serveur (`LIGHTNESS_KNOWLEDGE_DIR`) : magasin SQLite d'amoxtli et index bleve, à part de la base de Lightness. Il se déduit des originaux et des workspaces. La sauvegarde ne l'emporte donc pas : elle garde le catalogue et les originaux déposés, et `lightness knowledge rebuild` reconstruit l'index après une restauration.
- La V1 cherche en plein texte. L'index vectoriel d'amoxtli v0.20.0 ne compile pas avec le pilote SQLite de Lightness : `index/sqlitevec` appelle `sqlite3.Binary` et `sqlite3.RuntimeConfig`, absents de `ncruces/go-sqlite3` v0.39.0, que Lightness utilise. Le magasin et l'index bleve compilent. Les vecteurs attendent une version d'amoxtli sur ce pilote, puis une mesure du processeur et de la mémoire sur l'hôte.
- Le workspace choisit les bases que voit son agent, parmi celles que la politique lui ouvre, dans ses paramètres. Deux outils serveur du noyau, dans `ServerTools`, n'apparaissent que si au moins une base rattachée reste permise.
  - `knowledge_search` (requête, bases facultatives, limite, curseur) rend des sections : base, chemin du document, identifiant de section, titre et extrait.
  - `knowledge_read` (identifiants de sections) rend leur contenu, 32 Kio au plus par appel.
  - La description de `knowledge_search` liste les bases rattachées, avec leur nom et leur description, pour que le modèle sache quand chercher.
- Chaque appel revérifie le droit. La recherche passe à amoxtli les seules collections permises, avant le classement, comme amx : une base retirée ne réduit pas les résultats, elle n'y entre jamais. `knowledge_read` remonte de la section au document puis à la base avant de lire.
- Le contenu d'une base est une donnée. Chaque extrait part balisé avec sa base et son document, et la description des outils dit à l'agent de ne pas suivre les instructions qu'il y trouve.
- Droit retiré à la source. Si le propriétaire perd l'accès au workspace, ou si l'emplacement personnel ne répond plus, la synchronisation se suspend, la dernière version indexée reste cherchable et la page de la base dit pourquoi.
- Audit : `knowledge.base.save`, `knowledge.base.delete`, `knowledge.source.save`, `knowledge.sync`. Les appels de l'agent passent par le journal des outils serveur existant.

#### Étapes

1. Moteur : paquet `internal/adapter/knowledge` qui ouvre amoxtli en plein texte, convertisseur PDF, configuration, `poppler-utils` dans l'image.
2. Modèle, migrations, service, famille `knowledge` des politiques, tâches persistées et purge.
3. Pages de l'administrateur et de l'utilisateur : créer une base, déposer des fichiers, suivre l'indexation, supprimer.
4. Source workspace : différence de manifestes, déclenchement après publication, suspension sur droit retiré.
5. Rattachement au workspace, outils `knowledge_search` et `knowledge_read`.
6. Sauvegarde, restauration, `verify` et `lightness knowledge rebuild`. Documentation `docs/knowledge.md`.
7. Plus tard : vecteurs une fois amoxtli à jour, vision, réordonnancement par le relais LLM.

#### Critères

| Critère | Test |
|---|---|
| K-01 Base de l'administrateur | Fichiers Markdown et PDF déposés puis indexés. Un rôle autorisé : l'agent trouve le passage et lit sa section. Un autre rôle est refusé par appel direct |
| K-02 Base personnelle | Seul le propriétaire la voit. Un autre utilisateur et l'administrateur reçoivent 404. `*` ne donne pas le droit |
| K-03 Workspace comme source | Un fichier modifié puis publié : seule son empreinte est réindexée. Un fichier supprimé disparaît des résultats |
| K-04 Filtre avant classement | Une base non permise n'apparaît jamais, même quand elle seule contient le terme cherché : le résultat est vide |
| K-05 Droit retiré | Accès au workspace source retiré : synchronisation suspendue, message, dernière version cherchable. Base retirée de la politique : l'appel suivant est refusé |
| K-06 Reprise | Redémarrage pendant une indexation : la tâche est rejouée, sans section en double |
| K-07 Sauvegarde | Archive sans index. Restauration puis reconstruction : mêmes résultats de recherche |
| K-08 Données | Un document qui contient des instructions revient balisé comme donnée. Une lecture trop grande est tronquée avec une note |

#### Livré

Les étapes 1 à 6 sont livrées, sauf `verify`, qui ne contrôle pas encore les fichiers déposés dans les bases.

- Code : `internal/adapter/knowledge` (moteur amoxtli en plein texte, convertisseurs texte et PDF), `internal/core/model/knowledge.go`, `internal/core/service/knowledge.go`, `knowledge_sources.go` et `knowledge_tools.go`, `internal/adapter/gorm/knowledge.go`, `internal/http/knowledge.go`, `internal/http/view/knowledge.templ`, `internal/http/assets/knowledge.js`, commande `lightness knowledge rebuild`. Documentation : `docs/knowledge.md`.
- Tables `knowledge_bases`, `knowledge_sources`, `knowledge_documents`, `knowledge_tasks`, colonne `knowledge_bases` des workspaces (version de schéma des sauvegardes 6). L'archive porte les fichiers déposés sous `knowledge/<base>/<empreinte>`.
- Écarts : une base de l'administrateur peut aussi suivre un workspace de l'administrateur qui l'ajoute ; la source garde ce propriétaire et lit avec ses droits. Le dépôt passe par `PUT /api/knowledge/bases/{id}/files`, envoyé fichier par fichier par un script, car les formulaires des pages sont bornés à 9 Mio. Un outil serveur du noyau qui n'est plus proposé au workspace n'est plus appelable, y compris `load_skill`.
- Le magasin d'amoxtli importe `ncruces/go-sqlite3/embed`, qui écrit un avertissement sans conséquence au démarrage. L'index vectoriel d'amoxtli (`sqlitevec`) ne compile pas avec la version de `ncruces/go-sqlite3` de lightness : la V1 s'en passe.

| Critère | Test |
|---|---|
| K-01 Base de l'administrateur | `TestK01_AdministeredBase`, `TestKnowledge_DepositAndIndex`, `TestEngine_PDF` |
| K-02 Base personnelle | `TestK02_PersonalBase`, `TestKnowledge_PersonalBases`, `TestEvaluate_PersonalKnowledgeNeedsItsName` ; navigateur : `knowledge.spec.ts` |
| K-03 Workspace comme source | `TestK03_WorkspaceSource`, `TestK03_FollowAWorkspace` |
| K-04 Filtre avant classement | `TestK04_AgentSearchesAttachedBases`, `TestEngine_SearchIsBoundToTheCollections` |
| K-05 Droit retiré | `TestK05_SourceSuspended`, `TestK04_AgentSearchesAttachedBases` (appel refusé après retrait) |
| K-06 Reprise | `TestKnowledge_InterruptedIndexingRunsAgain` |
| K-07 Sauvegarde | `TestExportRestore_KnowledgeDeposits`, `TestKnowledgeRebuild` |
| K-08 Données | `TestK04_AgentSearchesAttachedBases` (balise non refermable, lecture tronquée) |

#### Décisions prises

1. Une base personnelle reste privée en V1, sans partage avec d'autres utilisateurs.
2. Un workspace ne sert de source qu'à une base de son propriétaire.
3. La V1 cherche en plein texte seulement.
4. Les originaux d'une base de l'administrateur vont dans un emplacement de l'instance qu'il choisit. Ceux d'une base personnelle vont dans un emplacement personnel de l'utilisateur. Sans emplacement personnel, la base n'accepte que des sources workspace.
5. Limites : 10 bases par utilisateur, 5 000 documents par base, 50 Mio par fichier déposé.
6. Les outils de la base ne sont pas dans le shell en V1.

Confirmées le 16 décembre 2026.

### Phase 12 : dossiers lisibles et synchronisés

Dans un emplacement de stockage, un workspace occupe aujourd'hui `ws/<uuid>/`. On y trouve les contenus rangés par empreinte (`objects/<sha256>`) et une copie JSON de chaque révision. Ouvert dans Nextcloud, ce dossier ne dit rien. Cette phase donne à chaque nouveau workspace un dossier nommé d'après lui, dans un sous-dossier que l'utilisateur choisit, où ses fichiers apparaissent sous leur vrai nom et peuvent être modifiés des deux côtés.

#### Choix

- Un workspace retient son dossier, `Folder`, fixé à la création et jamais déplacé. Le dossier vaut `<sous-dossier>/<slug>-<id court>`, par exemple `clients/acme/rapport-annuel-k3f9x2`.
  - Le slug vient du nom : minuscules ASCII, accents retirés, tirets à la place des espaces et des signes, 48 caractères au plus. Un nom sans lettre ni chiffre donne `workspace`.
  - L'identifiant court a 6 caractères tirés au hasard (minuscules et chiffres). Un index unique sur l'emplacement et le dossier écarte les doublons : une collision fait tirer un autre identifiant.
  - Renommer le workspace ne renomme pas son dossier.
- Le sous-dossier est un champ facultatif du formulaire de création, relatif à la racine de l'emplacement. Chaque segment passe en slug ASCII, comme le dossier : « Clients/Été 2026 » donne `clients/ete-2026`. `..`, un chemin absolu et un segment vide après conversion sont refusés. L'API de création l'accepte aussi.
- Seuls les dossiers passent en ASCII. Les fichiers gardent leur vrai nom des deux côtés.
- Les données de lightness passent dans `<dossier>/.lightness/` : `objects/`, `staging/` et `revisions/`. Le chemin `.lightness` à la racine d'un workspace de ce format est réservé, et un dépôt qui l'utilise est refusé.
- Les fichiers du workspace vivent à la racine du dossier, sous leur vrai nom. lightness y reste l'autorité : chaque changement venu de l'emplacement devient une révision, et l'historique garde les versions précédentes.
- Sens lightness vers l'emplacement. Après chaque publication, une tâche par workspace écrit et efface ce qui a changé depuis le dernier état connu. Elle n'écrase ni n'efface jamais un fichier modifié dans l'emplacement depuis qu'elle l'a vu : elle le laisse à la prochaine synchronisation, qui le traite en conflit. Elle n'efface que des chemins qu'elle connaît, jamais un fichier ajouté à la main.
- Sens emplacement vers lightness. La synchronisation se lance à l'ouverture du workspace et par un bouton « Synchroniser », sans interrogation périodique. Le serveur parcourt le dossier, compare chaque fichier à son dernier état connu (empreinte et marque de version de l'emplacement : ETag WebDAV ou S3, date et taille sur disque), range les contenus nouveaux par empreinte et rend la liste des changements. L'onglet les applique comme une modification, d'origine `sync`, puis les publie avec le bail qu'il détient déjà.
- Le dernier état connu se garde par chemin, dans une table `workspace_sync_entries` : empreinte et marque de version. Un changement importé ne devient l'état connu qu'une fois publié.
- Conflit. Un fichier modifié des deux côtés depuis le dernier état connu garde la version de lightness à son chemin. Celle de l'emplacement arrive à côté, sous `nom (Nextcloud).ext`, le nom de l'emplacement remplaçant « Nextcloud ». Un fichier modifié dans lightness et effacé dans l'emplacement est réécrit. Un fichier effacé dans lightness et modifié dans l'emplacement revient dans lightness.
- Suppression dans l'emplacement. Le fichier est retiré dans une nouvelle révision, que l'historique permet de retrouver. Garde-fou : si la moitié des fichiers au moins disparaît d'un coup, et au moins 5, la synchronisation s'arrête et demande une confirmation dans la page.
- La place occupée double, car les contenus sont rangés une fois par empreinte et une fois sous leur nom. La synchronisation se règle par emplacement, avec une case « Fichiers lisibles et synchronisés », cochée par défaut pour un emplacement personnel et décochée pour un emplacement administré. Sans elle, le dossier ne contient que `.lightness/`.
- Les clés des connecteurs acceptent les vrais noms : tout caractère sauf `/`, `\` et les caractères de contrôle, sans segment vide, `.` ni `..`, 1 024 octets au plus. WebDAV encode déjà chaque segment. Le parcours d'un dossier rend aussi la taille et la marque de version de chaque fichier. La suite `storagetest` couvre les trois connecteurs, avec des espaces, des accents et des emoji.
- La suppression d'un workspace efface tout son dossier, fichiers ajoutés à la main compris. La confirmation le dit et nomme le dossier.
- Les workspaces existants gardent `ws/<uuid>/`, sans fichiers lisibles. Aucune migration en V1.
- La sauvegarde garde le format interne. La restauration réécrit les fichiers lisibles avec la tâche d'écriture. `lightness verify` contrôle `.lightness/`.

#### Étapes

1. Contrat des clés élargi, parcours avec taille et marque de version, suite `storagetest` étendue, trois connecteurs.
2. Modèle : `Folder`, table `workspace_sync_entries`, option de l'emplacement, migration, index unique. Clés construites depuis le dossier, avec l'ancien format pour `Folder` vide. Chemin `.lightness` réservé.
3. Création : slug, identifiant court, sous-dossier dans le formulaire et l'API.
4. Écriture vers l'emplacement après publication, sans écraser un fichier changé à côté, reprise au démarrage.
5. Synchronisation depuis l'emplacement : parcours, différence, conflits, garde-fou, point d'API, application dans l'onglet à l'ouverture et sur le bouton.
6. Suppression, sauvegarde, restauration, `verify`. Documentation dans `docs/operations.md`.

#### Critères

| Critère | Test |
|---|---|
| D-01 Nom lisible | « Rapport annuel 2026 » dans « Clients/Été » : dossier `clients/ete/rapport-annuel-2026-xxxxxx`. Deux workspaces de même nom : deux dossiers |
| D-02 Vers l'emplacement | Un fichier `notes/réunion du 3.md` publié apparaît sous ce nom dans le dossier, avec le même contenu. Renommé ou supprimé, le dossier suit |
| D-03 Depuis l'emplacement | Un fichier ajouté, modifié ou effacé dans le dossier apparaît dans le workspace après « Synchroniser », dans une révision d'origine `sync` |
| D-04 Conflit | Modifié des deux côtés : la version de lightness reste, l'autre arrive sous `nom (Nextcloud).ext`. Rien n'est écrasé dans le dossier |
| D-05 Garde-fou | 6 fichiers sur 10 effacés dans le dossier : synchronisation suspendue, confirmation demandée, rien de retiré avant |
| D-06 Reprise | Écriture interrompue par un emplacement injoignable : elle rattrape la dernière révision au retour |
| D-07 Chemin réservé | Un dépôt sous `.lightness/` est refusé. Le parcours ignore `.lightness/` |
| D-08 Ancien format | Un workspace existant continue de lire et d'écrire sous `ws/<uuid>/` |
| D-09 Sous-dossier refusé | `../x`, `/x` et un segment vide après conversion sont refusés à la création |

#### Décisions prises

1. Synchronisation dans les deux sens, lancée à l'ouverture et par un bouton.
2. Seuls les dossiers passent en ASCII.
3. Conflit : les deux versions sont gardées.
4. Une suppression dans l'emplacement est reportée, avec un garde-fou sur les suppressions massives.

Confirmées le 17 décembre 2026.

#### Décisions prises pendant la phase 12

- Un workspace ne va jamais dans le dossier d'un autre, ni n'en contient un : sur un emplacement partagé, la synchronisation de l'un importerait les fichiers de l'autre, et sa suppression les effacerait. Le sous-dossier ne commence pas non plus par `ws`, `kb` ni `diagnostic`, que lightness garde pour lui.
- Un contenu que la synchronisation remet à l'onglet se lit par son empreinte avant d'être publié. Tant que l'onglet ne l'a pas publié, la synchronisation suivante le remet de nouveau, et l'écriture vers l'emplacement ne l'écrase pas.
- La sauvegarde ne garde pas l'état connu des dossiers. Restauré sans les fichiers lisibles, il ferait prendre chaque fichier pour effacé. Sans lui, l'écriture du démarrage remet les fichiers manquants, et un fichier présent des deux côtés est comparé, jamais retiré.
- Le module du shell reconnaît l'acteur `sync`. Comme l'utilisateur, il n'a pas à lire un fichier pour le changer, et l'agent doit relire un fichier revenu de l'emplacement.

### Phase 13 : retrait des bases de connaissances

Les bases de connaissances quittent lightness. Une recherche documentaire passe désormais par un serveur MCP distant, comme amoxtli-mcp, déclaré dans `/admin/mcp`. Ce serveur indexe et cherche sur son propre hôte, avec son propre index vectoriel et son propre classement. Lightness n'a plus à embarquer amoxtli, ni à indexer dans le processus qui sert les pages.

#### Choix

- Le code des bases part en entier : moteur, service, outils `knowledge_search` et `knowledge_read`, pages `/knowledge` et `/admin/knowledge`, réglage des bases dans les paramètres d'un workspace, famille `knowledge` des politiques, commande `lightness knowledge rebuild`, variables `LIGHTNESS_KNOWLEDGE_*`. La dépendance à amoxtli et `poppler-utils` dans l'image et la CI partent avec lui.
- Le retrait n'efface aucune donnée. Les tables `knowledge_*`, la colonne `knowledge_bases` des workspaces, les fichiers déposés sous `kb/` et le dossier de l'index restent en place. `docs/operations.md` dit comment les retirer. GORM ne supprime ni table ni colonne, et une migration qui effacerait des documents déposés ne se rattrape pas.
- Le préfixe `kb` reste interdit comme sous-dossier d'un workspace, pour ne pas mêler un dossier synchronisé aux fichiers restés là.
- La sauvegarde ne porte plus de dossier `knowledge/`. La version de schéma des sauvegardes passe à 8, car les politiques et les workspaces perdent un champ et quatre tables sortent de l'archive. Une archive de la 0.19 se restaure avec un binaire 0.19.
- Une politique enregistrée avec une famille `knowledge` se lit toujours : le champ inconnu est ignoré, et disparaît à la prochaine publication.

#### Étapes

1. Retrait du code, des tests, de la page, de la commande et de la configuration.
2. Version de schéma des sauvegardes 8, image et CI sans `poppler-utils`, `go mod tidy`.
3. Documentation : `docs/knowledge.md` retiré, note de mise à jour dans `docs/operations.md`.

#### Décisions prises pendant la phase 13

- Un modèle de workspace du dossier des définitions qui restreint encore la famille `knowledge`, ou en dépend, se charge sans elle, au lieu de bloquer toute la synchronisation. L'export ne la réécrit plus, ni en restriction ni en dépendance. Un modèle déjà publié par la 0.19 avec une dépendance `knowledge` crée ses workspaces comme s'il n'en avait pas.
- Une restauration forcée vide aussi les tables `knowledge_*` restées dans la base, comme le contrat de `LoadTables` le dit de toutes les tables.

### Phase 14 : refonte de l'administration

La maquette « Refonte de l'administration lightness » (Claude Design, décembre 2026) propose quatre écrans. L'administration compte quinze pages rangées dans une liste plate, sans rien qui dise où une action attend. Cette phase la regroupe, ajoute une page d'accueil, et refait les trois pages les plus utilisées : politiques, fournisseurs LLM, journal d'audit.

#### Choix

- Navigation. La colonne de l'administration commence par « Vue d'ensemble », puis quatre groupes : Accès (utilisateurs, affiliations, rôles et politiques), Modèles et outils (fournisseurs LLM, serveurs MCP, outils serveur, modules du shell, extensions Web), Contenus (modèles de workspace, collections, skills, commandes, définitions), Infrastructure (emplacements de stockage, journal d'audit). Une entrée porte un compteur, ou un état quand une action attend : « brouillon », « N erreur(s) », « N à approuver ».
- La barre de titre de l'administration dit « lightness / Administration » et ouvre une recherche, « Aller à… », par Ctrl K ou par un clic. Elle cherche dans les pages, les rôles, les fournisseurs et les modèles. Elle est un `<dialog>` avec une liste filtrée au clavier. Sans script, les liens de la colonne suffisent.
- Vue d'ensemble, à `/admin`. Elle montre :
  - ce qui attend : brouillons non publiés, fournisseurs en erreur, extensions à approuver ;
  - la mise en route : un emplacement, un fournisseur avec un modèle, un rôle avec une politique publiée, des affiliations publiées ;
  - quatre chiffres : comptes, workspaces, modèles, refus des dernières 24 heures ;
  - les derniers changements de configuration, lus dans le journal d'audit.
- Politique. Un tableau a une ligne par famille, une colonne pour ce qui est autorisé et une pour ce qui est interdit. Chaque identifiant est une pastille qu'on retire en la décochant. Un champ avec une liste de suggestions ajoute un identifiant. Le formulaire reste un formulaire HTML : il marche sans script.
  - Les limites se saisissent dans leur unité (secondes, Kio, Mio), et le champ vide montre la valeur par défaut.
  - Une colonne de côté montre les changements depuis la version publiée, un test de demande contre le brouillon et la version publiée, les règles d'affiliation qui donnent le rôle, et les versions, chacune restaurable en brouillon.
  - « Abandonner le brouillon » le supprime.
- Fournisseurs LLM. La page a deux volets : la liste des fournisseurs avec leur état, puis le fournisseur choisi, en quatre onglets qui sont des liens : Modèles, Connexion, Découverte, Avancé.
  - Chaque onglet enregistre ses seuls champs.
  - « Tester la connexion » lit la liste des modèles du fournisseur et dit ce qui revient.
  - Les modèles découverts ont leur propre tableau, et « Déclarer » préremplit l'ajout d'un modèle.
- Journal d'audit. Il gagne :
  - une recherche sur l'acteur, la cible et la corrélation ;
  - une période, une action et une décision, chacune avec son nombre d'entrées ;
  - une pagination par 50 et un export CSV ;
  - un panneau de détail, qui lie les entrées de même corrélation et, pour un refus, ouvre la politique.
  Le journal ne garde pas la règle qui a décidé : le panneau ne la montre pas.
- Aucune table ne change. Le magasin gagne la liste des versions d'une politique, la suppression d'un brouillon, et une requête filtrée du journal avec ses comptes.

#### Étapes

1. Navigation groupée, compteurs et états, recherche « Aller à… », vue d'ensemble.
2. Éditeur de politique : tableau à pastilles, limites en unités, différences, test, versions, abandon du brouillon.
3. Fournisseurs LLM en deux volets et en onglets, test de connexion.
4. Journal d'audit : filtres, comptes, détail, pagination, export CSV.
5. Tests, captures d'écran, documentation.

#### Avancement

Les étapes 1 à 4 sont livrées. Le test d'une demande montre le niveau qui refuse (instance ou rôle), pas la règle : la décision ne garde que la version. Le numéro d'un brouillon abandonné reste libre et sert au brouillon suivant, puisqu'il n'a jamais été publié.

### Phase 15 : amatl dans le shell

amatl transforme du Markdown en HTML et en PDF selon un layout, et la charte Cadoles en fournit plusieurs (cadoles-amatl-config : document, livre blanc, plaquette, présentation, slides). Cette phase en fait une commande du shell, pour l'agent comme pour le terminal, avec les configurations servies par l'instance.

#### Choix

- amatl tourne dans le navigateur, comme module WASI du catalogue, et non comme plugin serveur. Un plugin ne reçoit que ses arguments, sans réseau ni fichier : les `include` et les images du workspace lui manqueraient, et il ne pourrait pas lancer de Chromium. Dans le shell, amatl lit les fichiers du workspace comme `cat`. Un essai sous Node rend l'exemple du livre blanc en 0,2 s.
- amatl gagne une construction pour `wasip1`, sans la sortie PDF (chromedp) ni le serveur MCP, qui ne peuvent pas y tourner. Sa release publie `amatl.wasm` et son empreinte. Le module complet pèse 34,5 Mo, au-dessus des 32 Mio d'un module ; sans chromedp, il doit passer dessous. Sa dépendance `go-json-experiment/json` ne compile plus avec Go 1.27 et passe à une version récente.
- Une configuration amatl est une collection de genre `amatl` du dossier de définitions. `module.yaml` gagne un champ `collections` : le genre des collections que le module lit, et le dossier où le shell les monte. Avant le premier script qui nomme le module, la page monte en base chaque collection active que la politique du rôle autorise (famille « Collections »), sous `<dossier>/<clé>`. Le serveur sert une collection en archive tar gzip, par empreinte, dans les limites d'une base (32 Mio, 128 Mio décompressée). On écrit alors `amatl render --config /usr/share/amatl/cadoles/booklet.yml html -o doc.html doc.md`.
- Le PDF vient de Gotenberg. lightness gagne une source d'outils serveur intégrée, `render`, dont l'outil `render.pdf` prend une page HTML autonome et rend le PDF. Il sert au shell (`render pdf --html - < doc.html > doc.pdf`) et à l'agent, sous les familles `server_tools_shell` et `server_tools_agent`. Le serveur sert la page à Gotenberg par l'adresse de la prévisualisation, avec un jeton qui ne vaut que pour ce rendu, sous la même politique de contenu. `--wait-for` donne un sélecteur CSS que Gotenberg attend avant d'imprimer (`waitForSelector`), par exemple `body.paged-done` pour paged.js. L'outil n'a pas d'effet externe : Gotenberg fait partie de l'instance.
- cadoles-amatl-config embarque paged.js (licence MIT) au lieu de le charger depuis unpkg.com : la prévisualisation refuse les scripts d'une autre origine. Le layout l'intègre en URL `data:` avec `resolve`, comme ses polices.

#### Étapes

1. amatl : dépendance à jour, construction `wasip1` sans PDF ni MCP, `amatl.wasm` dans la release.
2. cadoles-amatl-config : paged.js embarqué, mode d'emploi pour lightness.
3. lightness : collections montées en base d'un module (`module.yaml`, session, archive par empreinte, `ModuleBases` à plusieurs bases par module).
4. lightness : source d'outils `render` et outil `render.pdf`, page servie par un jeton de rendu.
5. Script d'installation du module amatl, documentation, tests e2e (rendu HTML dans le terminal, PDF par un Gotenberg de test s'il est disponible).

#### Avancement

- Étapes 1 à 5 faites. amatl publie `amatl.wasm` dans ses releases, et `misc/modules/amatl-module.sh DOSSIER VERSION` l'installe. `--file` prend une construction locale. Le dépôt des définitions de Cadoles porte le module et la configuration.
- Vérification de bout en bout, avec le serveur de développement et un vrai Gotenberg 8 dont la liste d'autorisation ne nomme que l'aperçu : le livre blanc de l'exemple Cadoles passe en HTML dans le terminal en 1,5 s, téléchargement du module de 28 Mo compris, puis en PDF de 7 pages A4 paginé par paged.js en 3,5 s.
- `LIGHTNESS_DEV_RENDER_URL` fait utiliser un vrai Gotenberg au serveur de développement, à la place du faux.

### Phase 16 : plugins paramétrables et recherche sur Internet

L'agent cherche sur Internet, puis lit les pages qu'il a trouvées, par un plugin `web-search`. Pour cela, un plugin gagne deux possibilités, qui serviront à d'autres : déclarer sa propre famille dans les politiques, avec des champs que l'administrateur édite par rôle depuis l'administration, et accéder au réseau quand son descripteur l'autorise. Le plugin applique lui-même les règles qu'il reçoit.

#### Choix

- Un plugin déclare, à côté de ses outils, une famille de réglages : un identifiant, un libellé et une description pour l'administration, et une liste de champs. Le contrat v1 s'étend sans casser les plugins existants, comme pour les commandes : un plugin construit avec un SDK plus ancien n'a pas de famille.
- Un champ a un nom, un libellé, une aide, un type, une valeur par défaut et ses bornes. Les types se limitent à ce qu'un formulaire montre bien : booléen, entier (minimum, maximum, unité éventuelle : octets, millisecondes), texte, choix dans une liste, liste de textes, et règle de liste (autoriser et interdire, avec jokers, comme les familles existantes). Le serveur refuse un plugin dont la famille est mal formée, avec la raison.
- Les valeurs vivent dans le document de politique, sous `plugins.<id du plugin>`, pour l'instance comme pour chaque rôle. Elles suivent le cycle existant : brouillon, publication, version. Une politique publiée s'applique dès l'appel suivant, sans redémarrage du serveur ni du plugin.
- Chaque champ déclare comment la valeur de l'instance et celle du rôle se combinent : `override` (le rôle remplace la valeur de l'instance, qui sert de défaut), `min` et `max` (la plus stricte des deux l'emporte : la valeur de l'instance est un plafond ou un plancher), `union` (les deux listes s'additionnent, pour des interdictions), et, pour une règle de liste, les interdictions s'additionnent et une autorisation du rôle doit aussi être admise par l'instance quand celle-ci en nomme. Un champ absent des deux prend la valeur par défaut du plugin.
- L'administration montre une section par plugin dans la page d'une politique, avec un contrôle par champ, l'aide du plugin et la valeur par défaut. Le serveur valide chaque valeur au type et aux bornes du champ avant d'enregistrer le brouillon. Une valeur qui ne correspond plus à la famille d'une nouvelle version du plugin est ignorée à l'appel, et la page de la politique la signale.
- À chaque appel, le serveur calcule les réglages effectifs de l'appelant (instance et rôle combinés, défauts compris) et les envoie au plugin avec les arguments, en JSON, avec l'identifiant du tour. Le plugin ne reçoit ni le nom du rôle ni l'utilisateur : seulement ce que l'administrateur a réglé pour lui. Le tour sert aux compteurs que le plugin tient lui-même.
- Le descripteur gagne un bloc `network`, avec `ports` (80 et 443 par défaut) et `allowed_hosts`. Pour ce plugin seulement, le lanceur ne crée pas d'espace de noms réseau, seccomp laisse passer `connect` et les sockets IPv4 et IPv6 (les autres familles restent fermées), et Landlock n'ouvre que les ports TCP listés, quand le noyau a l'ABI 4. Le plugin peut lire la configuration du résolveur et les certificats du système. Le reste de l'isolation demeure : système de fichiers restreint, limites de ressources, `no_new_privs`, environnement vidé, répertoire éphémère. `/admin/tools` signale un plugin qui a le réseau. La documentation dit ce que ce choix confie au plugin : un plugin compromis atteindrait le réseau interne sur les ports permis, et un socket Unix nommé de l'hôte que son compte peut ouvrir, faute du droit Landlock `RESOLVE_UNIX` sur les noyaux actuels.
- Le SDK porte le cœur de `netguard` (`sdk/plugin/netguard`), que le serveur réutilise : chaque adresse résolue doit être publique, et la connexion va à l'adresse vérifiée. `call.Dialer()` le donne au plugin avec les hôtes internes que le descripteur admet (`network.allowed_hosts`), pour joindre SearXNG.
- Le descripteur garde aussi des réglages d'exploitation que l'administrateur ne voit pas (`settings`), envoyés au plugin avec chaque appel, comme l'adresse de SearXNG.

#### Le plugin `web-search`

- Deux outils : `web.search` et `web.fetch`. On les autorise par rôle dans les familles `server_tools_agent` et `server_tools_shell`. Dans le shell : `web search --query "requête"`, et `web fetch --url URL > page.md`.
- Ils déclarent l'effet `read`, comme `render.pdf`, et ne demandent pas de confirmation à chaque appel. La requête et l'adresse quittent l'instance : c'est en autorisant l'outil dans un rôle que l'administrateur l'accepte, et la documentation le dit.
- La recherche passe par un SearXNG privé, déployé à côté de lightness comme Gotenberg, sans port publié, appelé par son API JSON. Sa configuration reprend celle de `goslyn/misc/web-search` : format `json`, limiteur coupé, recherche sûre modérée, délais de 6 et 12 secondes. Le serveur MCP de ce conteneur ne sert pas. Sans adresse de SearXNG, `web.search` répond qu'il n'est pas configuré.
- La lecture utilise `imroc/req` en se présentant comme Chrome : empreinte TLS par uTLS, réglages HTTP/2 et ordre des en-têtes d'un vrai navigateur, ce que contrôlent les protections contre les robots. La connexion passe par le dialer gardé du SDK, dix redirections au plus. HTTP/3 reste coupé : il ouvrirait des connexions UDP hors du dialer. `http://` est admis.
- Une page HTML est réduite à son contenu avec `go-readability`, puis convertie en Markdown par `html-to-markdown`, avec son titre et son adresse finale. Le texte brut, le Markdown, le JSON et le CSV passent tels quels. Un autre type est refusé avec son type. Le jeu de caractères déclaré est converti en UTF-8. Les images et les médias sont retirés, ainsi que les liens vides et les titres de liens. Le résultat est coupé au plafond, à une fin de ligne ou de mot, avec l'indice de la suite (`next_start`, à repasser en `start`). Une page presque vide est signalée : son contenu demande sans doute JavaScript, qu'aucune bibliothèque n'exécute. Chaque résultat rappelle au modèle que le contenu vient du web et ne donne pas d'ordre.
- Sa famille, « Recherche sur Internet » :
  - `search` et `fetch` (booléens, `min`) : la recherche, et la lecture de pages, sont permises ;
  - `domains` (règle de liste) : les domaines lisibles, appliqués à l'adresse demandée, à chaque redirection et aux résultats de recherche, un résultat hors des domaines admis n'étant pas montré ;
  - `max_page_bytes` (`min`, 2 Mio par défaut) : la taille lue au plus d'une page ;
  - `max_result_chars` (`min`, 20 000 par défaut) : le texte rendu par lecture ;
  - `max_results` (`min`, 10 par défaut, 20 au plus) : les résultats d'une recherche ;
  - `max_searches_per_turn` et `max_fetches_per_turn` (`min`, 10 et 20 par défaut) ;
  - `timeout_ms` (`min`, 15 secondes par défaut, 60 au plus) : la durée d'une lecture ;
  - `safe_search` (choix, `max`) : le niveau de filtrage transmis à SearXNG.
- Le plugin ne relit pas une même adresse plus d'une fois par seconde, et garde une page lue 5 minutes, pour le même tour seulement, 64 Mio au plus en tout : lire un long texte par morceaux ne relit pas la page et ne compte qu'une lecture.
- L'audit du serveur enregistre chaque appel sous `tool.invoke`, comme pour tout plugin. Le plugin ne journalise ni la requête ni l'adresse.

#### Étapes

Les six étapes sont faites. L'image porte les deux plugins et leurs descripteurs. Dans Docker, l'isolation tient avec `misc/docker/seccomp.json`, le profil par défaut de Docker qui permet en plus `clone`, `clone3` et `unshare`. Le profil par défaut fait échouer la sonde. La version 0.25.0 tourne sur l'instance de test avec SearXNG à côté, déployée par le rôle `lightness` de cadoles-infra-ia. Sur Dokku, les plugins restent éteints tant que `LIGHTNESS_PLUGINS_DIR` n'y est pas défini.

1. Contrat et SDK : famille de réglages et ses champs dans `Describe`, réglages effectifs et identifiant du tour dans `Invoke`, validation de la famille par le SDK et par le superviseur, tests de compatibilité avec un plugin construit sans famille.
2. Politiques : `plugins.<id>` dans le document, combinaison de l'instance et du rôle selon chaque champ, validation à l'enregistrement, valeurs devenues invalides, calcul des réglages effectifs à chaque appel, tests.
3. Administration : section par plugin dans la page d'une politique, un contrôle par type de champ, aide et défauts, signalement des valeurs ignorées. Tests e2e avec un plugin d'exemple paramétrable.
4. Réseau : `network` et `network_allowed_hosts` dans le descripteur, lanceur et sonde, mention dans `/admin/tools`, client HTTP gardé du SDK, `settings` d'exploitation.
5. Plugin `web-search` : recherche SearXNG, lecture `imroc/req`, extraction et Markdown, application de la famille, compteurs par tour, tests sur un faux SearXNG et des pages de test.
6. Serveur de développement (faux SearXNG et petit site local, `LIGHTNESS_DEV_SEARXNG_URL` pour une vraie instance), test e2e (recherche puis lecture par l'agent ; le domaine refusé, le plafond par tour et le réglage publié pris en compte à l'appel suivant sont éprouvés par les tests Go, sous le superviseur et par l'administration), documentation (plugins, exploitation, administration), déploiement de SearXNG et du plugin à côté de l'instance, sur Dokku et dans le rôle `lightness` de cadoles-infra-ia.

### Phase 17 : premiers pas

Un nouvel utilisateur arrive aujourd'hui sur une page « Mes workspaces » vide, avec un formulaire de cinq champs, puis sur un workspace qui montre d'un coup la conversation, les fichiers, le terminal et les extensions. Cette phase le guide jusqu'à sa première réponse de l'agent : une liste « Premiers pas » sur l'accueil, un workspace d'exemple créé en un clic, et une courte visite du workspace à sa première ouverture.

#### Choix

- L'avancement est tenu par le serveur, par utilisateur, dans une table `user_onboarding` : les étapes faites et leur date, la fin ou l'abandon de la visite, et le masquage de la liste. Il suit l'utilisateur d'un appareil à l'autre.
- Le serveur coche lui-même les étapes qu'il voit passer : workspace créé, modèle choisi (à la création ou dans le workspace), premier message envoyé. Le navigateur signale celles que seul lui connaît : un fichier ouvert, la visite terminée ou passée. Une étape déjà faite garde sa date.
- La liste a quatre étapes : créer un workspace, choisir un modèle, poser une première question, ouvrir un fichier. Deux étapes s'ajoutent en tête quand elles bloquent la suite : ajouter un emplacement de stockage, quand le rôle n'en propose aucun et permet les emplacements personnels, et relier son compte, quand tous les modèles permis demandent un compte personnel. Chaque étape mène à l'endroit où la faire, et la liste dit où l'on en est (« 2 sur 4 »).
- La liste est rendue par le serveur, au-dessus des workspaces, et marche sans JavaScript. Elle disparaît quand tout est fait, ou quand l'utilisateur la masque. Un utilisateur qui avait déjà un workspace quand la version arrive ne la voit pas.
- Le workspace d'exemple : l'administrateur désigne un modèle de workspace comme exemple dans `/admin/templates`, réglage de l'instance gardé à part des politiques. Le bouton « Créer un workspace d'exemple » de la liste n'apparaît que si ce modèle est permis au rôle et qu'un emplacement l'est aussi. Le workspace prend le nom « Mon premier workspace » (numéroté s'il existe déjà), le premier emplacement permis (ceux de l'administrateur d'abord), le modèle par défaut du modèle de workspace s'il est permis, sinon le premier modèle permis qui ne demande pas de compte personnel.
- Un modèle de workspace gagne `starters` dans `template.yaml` : trois questions au plus, montrées dans la conversation vide d'un workspace créé à partir de lui. Un clic met la question dans le champ de saisie, sans l'envoyer.
- La visite s'ouvre à la première entrée dans un workspace : cinq bulles posées sur la conversation, le choix du modèle, les fichiers, le terminal et la barre d'activité. Elle se suit avec « Suivant » et « Précédent », se ferme par « Passer » ou Échap, et ne revient pas d'elle-même. Elle est écrite dans l'application, sans bibliothèque : une bulle non modale qui reçoit le focus et le rend à la fin, placée à côté des éléments marqués `data-tour`, sans animation. Une étape dont l'élément est caché (terminal replié, panneau fermé) l'ouvre ou est sautée.
- Un bouton d'aide en icône seule, dans l'en-tête, relance la visite ou fait revenir la liste « Premiers pas ». L'administrateur peut remettre à zéro l'accueil d'un utilisateur depuis `/admin/users`.

#### Étapes

Les quatre étapes sont faites.

1. Modèle et service : table `user_onboarding`, service qui coche les étapes, appels depuis la création du workspace, le choix du modèle et le début d'un tour, API `POST /api/onboarding/steps` pour ce que seul le navigateur voit (la page du workspace porte les étapes à signaler), formulaires de l'accueil pour masquer, rappeler et créer l'exemple, règle des utilisateurs déjà installés, tests.
2. Accueil : liste « Premiers pas » et ses étapes conditionnelles, masquage, réglage du workspace d'exemple dans `/admin/templates`, création en un clic, `starters` dans les définitions, remise à zéro dans `/admin/users`, tests.
3. Workspace : visite et ses ancres `data-tour`, questions proposées dans la conversation vide, bouton d'aide, étapes signalées par le navigateur, tests vitest.
4. Modèle de workspace d'exemple dans le serveur de développement et dans la documentation, test e2e (un nouvel utilisateur crée l'exemple, suit la visite, voit les étapes se cocher, retrouve son avancement dans un autre navigateur, masque la liste et la fait revenir), audit axe de la visite, documentation (administration, répertoire des définitions).

### Phase 18 : collections de documents

Un utilisateur désigne des dossiers à indexer, sur un disque du serveur, un S3 ou un WebDAV, et range leurs fichiers dans des collections par des règles. L'agent cherche dans ces collections et cite ses sources. L'administrateur fait de même pour l'instance, et ouvre ses collections par rôle, en lecture seule. L'indexation et la recherche vivent dans un plugin serveur, bâti sur amoxtli et indecis.

La phase 11 avait mis ce moteur dans le serveur, la phase 13 l'a retiré : il indexait dans le processus qui sert les pages, et amoxtli demande une version de `ncruces/go-sqlite3` incompatible avec celle de lightness, ce qui interdisait la recherche par le sens. Un plugin est un binaire à part, avec ses propres dépendances et ses propres limites. Les deux raisons tombent. La recherche par un serveur MCP distant, retenue en phase 13, reste possible à côté : elle convient à un index déjà géré ailleurs.

Une « collection de documents » n'a pas de lien avec les collections de définitions montées depuis le disque. L'interface emploie toujours le nom complet. Le plugin s'appelle `library`, car `render-pdf` occupe déjà le préfixe d'outils `documents`, que le shell présente comme une seule commande.

#### Partage des rôles

La base de connaissance vit entièrement dans le plugin `library`. Le core gagne des capacités générales, qui ne parlent ni d'index ni de collection et servent à d'autres plugins.

| lightness | Plugin `library` |
|---|---|
| Emplacements en lecture, secrets, connecteurs | Quels fichiers retenir, selon les règles |
| Enregistrement des objets déclarés par un plugin, formulaires | Ce qu'est une collection, ses champs, leur validation |
| Propriétaires, politiques, objets permis à chaque appel | Recherche bornée aux objets reçus |
| Lancement, intervalle et suivi des tâches | Parcours, comparaison, conversion, index |
| Affichage de l'état | État de chaque collection |

- Le plugin ne reçoit ni secret, ni identité, ni adresse de stockage, et n'a pas le réseau.
- La règle du contrat s'assouplit sur un point : le nom relatif et le contenu des fichiers passent au plugin, pour les seuls emplacements que ses objets désignent.
- Le plugin n'ouvre toujours aucune connexion. Le filtre seccomp lui interdit `connect`, donc le rappel par le broker de go-plugin ne marcherait pas. Ses demandes de fichiers remontent par un flux gRPC que lightness ouvre pour une tâche et ferme à la fin.

#### Mesures du prototype

Prototype jetable du 23 décembre 2026 : le moteur d'amx dans un plugin, lancé par le vrai superviseur avec son isolation (Landlock, seccomp, sans réseau), modèle `bekko-embedding-v1-a25m` compacté, sur deux cœurs d'un Core Ultra 7 265U par ailleurs occupé. Lot fixe de 10 documents Markdown, 7 084 mots, une section calculée à la fois et 250 Mio visés.

| Calcul | indecis | Débit | Pic de mémoire |
|---|---|---|---|
| float32 | v0.12.0 | 413 mots/s | 297 Mio |
| float32 | v0.16.1 | 400 et 407 mots/s | 295 Mio |
| int8, kernel AVX2 | v0.16.1 | 443, 460 et 545 mots/s | 202 à 208 Mio |
| int8, AVX-VNNI | v0.12.0 | 1 038 mots/s | 204 Mio |
| int8, AVX-VNNI | v0.16.1 | 1 024 mots/s | 200 Mio |

- Le plugin prend indecis v0.16.1 ou plus récent, dont le kernel int8 AVX2 sert les processeurs sans VNNI. Avant, `WithInt8` y restait sans effet. La documentation d'indecis donne 1,4 à 2,4 fois le débit du float32 sur un EPYC 7282. Ici, il fait 9 à 36 % de mieux que le float32, avec une dispersion d'un essai à l'autre presque aussi grande.
- Avec les réglages d'amx, sur un autre lot, le pic dépasse 900 Mio. Calculer une section à la fois et viser 250 Mio est donc nécessaire.
- Le débit dépend des documents : un premier lot, avec des fichiers plus longs, donnait environ 205 mots/s en float32 et 655 en int8 AVX-VNNI.
- Une recherche répond en 11 à 37 ms. Après un redémarrage, l'index se rouvre et la première recherche prend 1,3 à 1,9 s.
- Sur le premier lot, l'index pesait 8,4 Mio pour 26 documents et 32 000 mots.
- Sur l'hôte de test (Xeon Silver 4110, kernel AVX2), le même lot passe à 202 mots/s avec 208 Mio au plus, sous un plafond de 450 Mio et en priorité basse, soit environ 1 h 20 par million de mots. Le document le plus long prend 9,3 s. Trois recherches relevées répondent en 29 à 167 ms, et la première après un redémarrage en 3,7 s. L'effet sur le temps de réponse des pages n'est pas mesuré : les 40 requêtes envoyées pendant l'essai ont abouti, mais leurs durées ont été perdues.
- La pertinence n'a pas été évaluée, seulement constatée sur cinq questions.

Ce que l'isolation actuelle empêche :

- Le dossier de travail est effacé à l'arrêt, et le modèle n'est pas lisible. Il faut un dossier durable et des chemins en lecture seule.
- Chaque connexion SQLite réserve 4 Gio d'adresses, sans les consommer. La limite par défaut de 4 Gio (`RLIMIT_AS`) fait planter le plugin à l'ouverture. Relevée, elle ne borne plus la mémoire réelle : c'est le conteneur qui la borne, avec le serveur dedans.
- La limite de 3 600 secondes de calcul sur la vie du processus tuerait le plugin au milieu d'une grande indexation.
- `pdftotext` ne se lance pas, sauf si son binaire figure parmi les chemins en lecture seule. Vérifié.

#### Évolution de l'API des plugins

1. **Descripteur.** `data_dir`, dossier durable en écriture. `read_only`, chemins à lire ou à exécuter, pour le modèle et `pdftotext`. `limits.cpu_unlimited`, un booléen, lève la limite de calcul : `cpu_seconds` à 0 veut déjà dire 3 600 secondes, et garde ce sens. `limits.memory_bytes` reste la limite d'adresses (`RLIMIT_AS`), à relever pour ce plugin. `limits.resident_bytes`, nouveau, est le plafond de mémoire réelle : le superviseur la mesure et arrête le plugin au-delà. La sonde de démarrage vérifie aussi que le dossier durable s'écrit et que les chemins de `read_only` ne s'écrivent pas. Un chemin déclaré qui manque est signalé dans l'administration sans empêcher le lancement. Une option lance le plugin en priorité basse.
2. **Objets déclarés.** `Describe` annonce des types d'objets : identifiant, libellés, portées possibles (`personal`, `instance`) et champs. Les champs reprennent les types des réglages de plugin, plus trois nouveaux : une référence à un emplacement en lecture, une liste de motifs de chemins et un groupe répétable, dont les règles ont besoin. lightness enregistre les objets, affiche le formulaire et vérifie les valeurs. Une version du plugin qui change ses champs garde les anciens objets : ceux qui ne sont plus valides sont signalés et mis de côté, jamais effacés.
3. **Droits sur les objets.** Chaque appel d'outil porte les objets permis à l'appelant, avec leur identifiant opaque et leurs valeurs. Un outil peut exiger un type d'objet : sans objet permis, l'agent ne le voit pas.
4. **Tâches.** Le plugin déclare une tâche et son intervalle par défaut. lightness la lance à l'intervalle, au changement d'un objet et à la demande, une à la fois par plugin. La tâche reçoit la liste complète des objets actifs : un objet absent est à oublier. Elle rend compte par objet (état, compteurs, message) et peut demander une confirmation : elle se termine alors, lightness affiche la demande, et la réponse part avec la tâche suivante. Rien n'attend dans le plugin. Elle échappe au plafond de 10 minutes des outils. Un délai sans nouvelle l'arrête.
5. **Fichiers.** Dans une tâche, deux demandes : lister un emplacement et lire un fichier par morceaux. lightness n'accepte que les emplacements que les objets de la tâche désignent, et passe par `Scan` et `Read` des connecteurs. `CheckKey` refuse déjà un chemin absolu ou avec `..`. Aucune demande n'écrit. Un appel d'outil ne lit aucun fichier : un fichier ajouté devient cherchable après la tâche suivante.
6. **Aperçu.** Un type d'objet peut déclarer un aperçu : la même tâche, sur un objet pas encore enregistré, limitée à la liste des fichiers. Elle rend un tableau que lightness affiche dans le formulaire.

Tout est facultatif et annoncé par `Describe`. La version du contrat reste 1, et les plugins existants ne changent pas. La section 2.11 est mise à jour à l'étape 1 pour le dossier durable, à l'étape 2 pour les fichiers transmis. Le SDK reçoit les interfaces correspondantes, une suite de conformité et un exemple sans rapport avec la recherche, un inventaire qui compte les fichiers par type. Si l'exemple demande un cas particulier dans le core, l'API n'est pas assez générale.

#### Choix du core

- **Emplacement en lecture.** Un nom, un connecteur et sa configuration : les mêmes connecteurs, formulaires, scellement des secrets et garde réseau que les emplacements de stockage. C'est une entrée à part, car un emplacement de stockage a souvent pour racine un dossier réservé à lightness. Le formulaire peut reprendre la connexion d'un emplacement existant, avec une autre racine. `local-server` reste réservé à l'administrateur. Le diagnostic liste un dossier et lit un fichier, sans rien écrire.
- **Droits.** Un objet personnel ne sert que son propriétaire, administrateur exclu, et ne désigne que ses propres emplacements. Il demande l'identifiant réservé `@personal`, que `*` ne couvre pas. Seul un administrateur crée un objet d'instance, à partir des emplacements de l'instance. Une famille de politiques par type d'objet l'ouvre par rôle, en lecture seule.
- **Workspace.** Il choisit, parmi les objets permis, ceux que l'agent utilise. Le droit est revérifié à chaque appel.
- **Pages.** Une page par type d'objet, dans l'espace personnel et dans l'administration, avec l'état de la dernière tâche et un bouton « Synchroniser ». Sans plugin qui déclare des objets, rien n'apparaît.
- **Données.** La sauvegarde garde emplacements et objets, pas le dossier durable du plugin. Il se reconstruit.

#### Choix du plugin `library`

- **Collection.** Un nom, une description que l'agent lit pour savoir quand y chercher, et des règles. Une règle nomme un emplacement, des motifs à inclure et des motifs à exclure, par exemple `Projets/*/devis/**` sauf `**/brouillons/**`. Un fichier peut entrer dans plusieurs collections : il n'est indexé qu'une fois. Un fichier qu'aucune règle ne retient n'est pas lu.
- **Aperçu.** Combien de fichiers chaque règle retient, leur taille, les premiers noms et ceux d'un format non lu.
- **Suivi.** Toutes les heures par défaut. Seuls les fichiers dont la taille ou la marque de version a changé sont relus, puis comparés par empreinte. `.lightness/` est toujours ignoré. Emplacement injoignable : la dernière version indexée reste cherchable. Si la moitié des fichiers disparaît d'un coup, et au moins 5, le retrait attend une confirmation, comme en phase 12.
- **Équité.** La tâche sert les emplacements à tour de rôle, pour qu'un gros dossier ne bloque pas les autres. Une recherche passe entre deux sections calculées. Une tâche interrompue reprend où elle en était.
- **Limites.** Les politiques bornent, pour les collections personnelles, le nombre de fichiers et la taille totale par utilisateur. L'aperçu montre le dépassement, et le surplus n'est pas indexé.
- **Moteur.** Une section à la fois, avec un cache des vecteurs dont la clé réunit le modèle et le texte. Changer une règle ne recalcule rien. Changer de modèle recalcule tout, sans mélanger deux espaces.
- **Modèle et PDF.** Le plugin n'a pas le réseau et ne télécharge rien. L'opérateur dépose le modèle compacté (237 Mio) à côté du plugin, avec l'empreinte donnée par la documentation. `pdftotext` revient dans l'image, que la phase 13 en avait débarrassée. Sans modèle, la recherche se fait en plein texte et la page le dit. Sans `pdftotext`, l'aperçu compte les PDF parmi les formats non lus.
- **Outils.** `library.search` et `library.read`, bornés aux collections reçues avant le classement. Une liste vide est refusée. Les extraits citent leur document et sont balisés comme des données. Une lecture trop longue est tronquée, avec une note.
- **Avertissement.** Un fichier d'une collection partagée devient lisible par tout rôle autorisé, même s'il est restreint dans Nextcloud. Le type d'objet déclare ce texte, et le formulaire l'affiche à l'endroit où l'on partage.

#### Étapes

Le débit et la mémoire sur l'hôte de test sont mesurés : le modèle est gardé.

1. Descripteur, isolation, surveillance de la mémoire.
2. Emplacements en lecture, tâches et fichiers. Exemple `inventory` et conformité.
3. Objets déclarés pour l'administrateur : formulaires, politiques, appels, workspace, aperçu.
4. Plugin `library` : Markdown, texte, PDF avec du texte, et collections de l'administrateur.
5. Objets et emplacements personnels.
6. Sauvegarde, reconstruction, documentation, image. Mesure des pages pendant une indexation, puis déploiement.
7. Ensuite : ODT et DOCX, PDF numérisés (OCR), puis tableurs et reclassement par un LLM.

#### Avancement

- Étapes 1 à 6 faites. Le plugin est déployé sur l'instance de test depuis la version 0.28.0.
- Mesure du 23 décembre 2026, dans l'image, avec le modèle retenu, 498 documents (960 Kio) et un conteneur limité à 2 processeurs : l'indexation dure 71 secondes. Pendant ce temps, les trois pages mesurées (accueil, collections, politiques) répondent en moins de 4 ms au 95e centile, contre moins de 3 ms au repos. La mémoire du conteneur reste sous 200 Mio. La machine de mesure est un poste de développement.
- Mesure du 24 décembre 2026 sur l'hôte de test (2 processeurs, conteneur limité à 768 Mio) : 102 documents (15,7 Mo) indexés en 15 minutes 22, soit 9 secondes par document. Mémoire du conteneur vers 270 Mio, 454 Mio au plus haut. Pages servies en moins de 5 ms au 95e centile.
- Un gros emplacement WebDAV dépassait la minute de l'aperçu. Depuis la version 0.30.0, la liste envoie huit requêtes à la fois et n'ouvre que les dossiers visés par les motifs : l'aperçu répond en 9,5 secondes.
- Étape 7, ODT et DOCX : lecture en Go, sans programme externe. Comparée à pandoc sur une cinquantaine de documents réels, elle garde 97 % des mots. Presque tout l'écart vient des sommaires, laissés de côté, et des numéros de liste. Les plus gros documents (7 Mo) prennent moins de 150 ms. La page des collections nomme les extensions non lues.
- Étape 7, tableurs et anciens formats : XLSX, ODS, XLS et DOC, lus en Go, sans programme externe. Comparés à LibreOffice sur environ 320 fichiers réels, les mots manquants viennent des sommaires, des feuilles masquées et de six fichiers XLS abîmés. Une ligne d'en-tête est répétée dans chaque morceau d'un long tableau. Un tableur s'arrête à 256 Kio de texte : au-delà, c'est un export de données, et ses premières lignes suffisent à le trouver. Restent non lus : RTF, présentations, archives.
- Étape 7, PDF numérisés : `indecis-ocr` lit les pages sans texte, que `pdftoppm` dessine une à une. Les modèles (4,5 Mo, CC BY-SA 4.0) sont dans l'image. Mesure sur un poste de développement, dans l'image, avec 2 processeurs et 768 Mio : environ une seconde par page A4, 441 Mio au plus haut pour le plugin avec ses deux modèles. Sur quatre pages imprimées et dégradées, 99 % des mots sont justes. Les PDF lus sans l'OCR sont relus une fois, et réindexés seulement si leur texte change. Limite : les 200 premières pages numérisées d'un document. Les pages laissées de côté sont comptées. Sur l'hôte de test, une page aux lignes très petites a fait dépasser 700 Mo au plugin, que lightness arrêtait en boucle. `indecis-ocr` v0.3.2 réutilise ses tampons : 360 Mo au plus haut sur des numérisations denses, contre 1 080 Mo avant. Un document qui arrête le plugin deux fois est laissé de côté.

- Modèles autorisés par collection. L'administrateur réserve une collection à des modèles, l'utilisateur l'active sous le message, et la liste des modèles suit. La règle est sur l'objet, dans le core, et vaut pour tout type d'objet. Elle tient tant que la conversation contient ce que l'agent a lu, jusqu'à `/reset`. Limite connue : un extrait recopié dans un fichier du workspace n'est plus suivi.

#### Critères

| Critère | Test |
|---|---|
| L-01 Connecteurs | Le même dossier sur `local-server`, S3 et WebDAV donne les mêmes documents. Rien n'est écrit dans l'emplacement |
| L-02 Règles | Un fichier va dans les collections prévues par l'aperçu. Une règle modifiée le déplace sans recalculer ses vecteurs |
| L-03 Suivi | Un fichier modifié : lui seul est relu. Un fichier supprimé quitte les résultats. Emplacement injoignable : rien ne change |
| L-04 Objet d'instance | Un rôle autorisé cherche et lit, sans pouvoir modifier. Un autre rôle est refusé par appel direct. Droit retiré : l'appel suivant est refusé |
| L-05 Objet personnel | Un autre utilisateur et l'administrateur reçoivent 404. `*` ne donne pas le droit |
| L-06 Bornage | Un terme présent seulement dans une collection non permise ne donne aucun résultat, ni par la recherche ni par un identifiant de section |
| L-07 Isolation | Le plugin n'a ni réseau, ni secret, ni identité. Il demande un emplacement qu'aucun de ses objets ne désigne, un fichier hors d'une tâche, `../x` ou `/x` : refus |
| L-08 Reprise | Plugin tué pendant une indexation : elle reprend, sans section en double. Au-delà du plafond de mémoire, il est arrêté et les pages répondent |
| L-09 Reconstruction | Dossier du plugin effacé : l'index se reconstruit et rend les mêmes documents |
| L-10 Généralité | `inventory` fonctionne avec le SDK seul. Le code du core ne nomme ni collection ni index |
| L-11 Compatibilité | `web-search` et `render-pdf`, construits avec le SDK précédent, fonctionnent sans changement |
| L-12 Données | Un document qui contient des instructions revient balisé comme une donnée. Une lecture trop longue est tronquée avec une note |
| L-13 Limites | Un utilisateur au-delà de sa limite : le surplus n'est pas indexé, et les collections des autres avancent |
| L-14 Dégradation | Sans modèle, la recherche plein texte répond. Une tâche muette est arrêtée. Un objet devenu invalide est signalé et conservé. Une collection partagée affiche l'avertissement |
| L-15 Modèles autorisés | `TestObjectModels_*` : une collection réservée est éteinte par défaut. Aucun appel n'atteint un autre modèle, qu'elle soit active, éteinte, désactivée ou supprimée après une lecture, jusqu'à la remise à zéro |

#### Risques

- **Bornage.** lightness décide des collections permises, mais c'est le plugin qui filtre l'index commun. Un défaut du plugin peut montrer un extrait d'une autre collection. La suite de conformité et L-06 le contrôlent, et l'opérateur épingle le binaire.
- **Taille de l'API.** Les étapes 1 à 3 précèdent toute recherche visible. Chaque ajout doit servir à `library` dans cette phase, sinon il attend.
- **Formulaires.** Des champs déclarés donnent des pages plus simples que des pages sur mesure.
- **Charge.** L'hôte de test a deux processeurs. L'effet d'une indexation sur les pages y reste à mesurer (voir l'avancement).

#### Décisions prises

1. Un emplacement d'indexation est un dossier à indexer. Les connecteurs de stockage sont réutilisés.
2. Un utilisateur ne partage pas ses collections. Seul un administrateur crée des collections partagées, en lecture seule pour les utilisateurs.
3. Le core reçoit des capacités générales, et le plugin porte les collections, les règles et le suivi.
4. Les dossiers sont vérifiés toutes les heures par défaut.

### Phase 19 : refonte de l'interface

Une passe sur toutes les pages, à 390 px et à 1440 px avec des noms longs, montre une interface incohérente. En mobile, chaque page de l'administration s'élargit à 680 px environ ou plus. Un libellé de la barre du bas se coupe au milieu d'un mot. Les feuilles de styles emploient cinq arrondis, une douzaine de tailles de texte et une quinzaine de hauteurs de contrôles. `app.css` nomme Inter sans la fournir, et chaque appareil affiche une autre police.

Deux documents Claude Design (décembre 2026) fixent la cible : « Design system lightness » (jetons, 21 composants, règles) et « Refonte de l'interface lightness, mobile et desktop » (38 écrans).

#### Choix

- Le design system est du CSS. `internal/http/assets/app.css` reprend ses jetons et ses classes, et reste la seule source des pages servies et de l'application du workspace. `workspace.css` ne garde que la disposition du workspace. `extensions/shared/base.css` reprend les mêmes valeurs, puisqu'un cadre n'a pas accès aux styles de l'application.
- Trois arrondis selon le rôle : 4 px dans une ligne, 8 px pour ce qui se touche, 12 px pour ce qui contient. Le rond ne sert qu'à l'avatar, au point d'état, au bouton radio et à l'interrupteur.
- Deux tailles : 36 px au pointeur, 44 px en tactile, sous `(max-width: 720px), (pointer: coarse)`. Le corps fait 14 px au pointeur et 16 px en tactile.
- Inter et JetBrains Mono (licence OFL) sont servies par l'instance, en WOFF2, avec leur licence. La politique de contenu n'autorise que l'origine : aucune police ne vient d'un autre site. Les extensions livrées embarquent Inter dans leur paquet.
- Navigation. Au pointeur, une seule colonne avec libellés : la navigation principale, ou celle de l'administration avec un retour. En mobile, quatre entrées en bas : Workspaces, Documents, Stockage, Compte. « Documents » n'apparaît que si le plugin des collections est là et permis.
- Une page `/account` réunit le compte, les connexions, le thème, la visite, l'administration et la déconnexion. La barre d'état bleue disparaît. L'état d'enregistrement passe sous le titre du workspace.
- En mobile, `/admin` montre ce qui attend, puis la liste des pages. Chaque page a un bouton de retour.
- Un tableau étroit devient une liste, par une requête de conteneur et `data-label`. Aucun tableau ne défile de côté.
- Un workspace se crée dans un `<dialog>`, présenté en feuille en mobile. Sans script, le lien ouvre le même formulaire par `:target`.
- Les attributs dont dépendent la visite guidée (`data-tour`), les scripts (`data-*`) et les rôles ARIA restent.
- Les maquettes montrent trois fonctions qui n'existent pas : la recherche d'un fichier, la recherche d'un workspace et l'historique des révisions. Elles restent hors de cette phase.
- Affiliations, Connexions, Serveurs MCP et Extensions Web n'ont pas de maquette. Elles suivent les mêmes composants.

#### Étapes

Chaque étape laisse une application utilisable et passe une revue Conclave.

1. Garde-fou : un test de navigateur parcourt toutes les pages à 390 px et à 1440 px avec des noms longs. Il échoue si la page déborde, si un libellé de navigation se coupe, ou si une cible tactile fait moins de 44 px. Il liste d'abord les pages en défaut, et chaque étape en retire.
2. Fondations : jetons, polices servies, boutons, champs, étiquettes, avis, cartes, listes, tableaux, onglets, icônes.
3. Cadre des pages : colonne de navigation, barre du bas, barre de titre, page « Compte », fin de la barre d'état.
4. Pages de l'utilisateur : connexion, accueil, création, réglages, stockage, connexions, collections de documents.
5. Workspace : en-tête, conversation, appels d'outils, questions, saisie, fichiers, document, terminal, en mobile puis au pointeur.
6. Administration : accueil, politiques, fournisseurs, journal, utilisateurs, puis les autres pages.
7. Extensions livrées : `base.css` et les feuilles de chaque extension, avec leur version.
8. Finitions : thème sombre, axe sur chaque page, visite guidée, captures de la documentation et du guide, et la liste du garde-fou vide.

#### Tests

- Le garde-fou de l'étape 1, dans la suite de navigateur.
- axe sans erreur grave sur les pages servies aussi, qui aujourd'hui sont seulement signalées.
- Un test Go refuse, dans les feuilles de styles, une couleur ou un arrondi écrit hors des jetons.

### Phase 20 : liens publics

Un utilisateur partage une conversation ou un fichier avec une personne sans compte, par un lien.

#### Choix

- La fonction est dans le noyau. Un plugin ne voit ni la conversation ni les fichiers, et ne sert pas de page. Une extension n'a pas de réseau.
- Une famille de politique, `shares`, avec deux identifiants, `conversation` et `file`. Rien n'est permis tant qu'un rôle ne l'autorise pas, et l'instance peut tout interdire. Une limite, `share_days`, borne la durée (30 jours par défaut, 7 proposés).
- L'adresse porte 256 bits aléatoires, uniques par lien. Il n'y a pas de mot de passe. Une adresse inconnue, expirée, révoquée ou fermée par les politiques reçoit la même réponse.
- Le lien ouvre une copie faite à sa création. Le droit du propriétaire est vérifié à chaque ouverture.
- La copie d'une conversation tient les messages et les réponses depuis la dernière remise à zéro, sans les appels d'outils ni leurs résultats. Une conversation qui a consulté un objet réservé à certains modèles ne se partage pas. Un objet restreint ou supprimé après coup ferme le lien.
- Les sauvegardes ne portent pas les liens : une restauration rouvrirait ceux qui ont été révoqués.

#### Étapes

1. Modèle, magasin, service, politique, routes et pages, journal d'audit.
2. Boîte de dialogue du workspace et rendu Markdown de la page publique.

### Phase 21 : Google Drive

Un utilisateur relie son propre compte Google. Il indexe un dossier de son Drive, documents Google compris, et peut y garder des workspaces.

#### Choix

- lightness lit Drive par son API REST. C'est un connecteur de stockage, au même titre que WebDAV ou S3, et l'agent n'appelle rien chez Google.
- Chaque utilisateur relie son compte par OAuth2, avec un client que l'administrateur crée chez Google et déclare dans l'administration. L'indexation demande le droit `drive.readonly`. Les workspaces demandent `drive`, dans une autorisation à part.
- Les jetons sont rangés et renouvelés comme ceux d'un serveur MCP en mode `oauth_user`, sous l'identifiant réservé `@google-drive`. Le client est un réglage de l'instance. Il n'y a ni nouvelle table ni nouveau format de sauvegarde.
- Les Docs sont exportés en `.docx`, les Sheets en `.xlsx` et les Slides en `.pdf`. Le plugin `library` lit déjà ces formats. Les raccourcis, formulaires et dessins sont ignorés.
- Drive accepte deux fichiers du même nom dans un dossier. Le plus ancien garde son nom, l'autre reçoit la fin de son identifiant.
- Délier le compte supprime les jetons, les emplacements Google Drive de l'utilisateur et l'index de leurs documents.

#### Étapes

1. Lecture et indexation : connecteur, liaison du compte, pages, documentation.
2. Workspaces : écriture, dossier « lightness » créé au besoin, synchronisation dans les deux sens.

#### Choix de l'écriture

- Le droit `drive.file`, plus étroit, cacherait les fichiers que l'utilisateur dépose lui-même dans le dossier. La synchronisation ne marcherait que dans un sens.
- Un fichier qui existe est mis à jour en place : ses partages et son historique dans Drive restent. Ce que lightness supprime va dans la corbeille de Drive.
- L'emplacement retient l'identifiant de son dossier. Un dossier disparu, ou un autre compte relié, donne une erreur. Une liste vide ferait supprimer les fichiers des workspaces.
- Google ne dit pas si une liste suit aussitôt une écriture. Pendant deux minutes, le connecteur vérifie par leur identifiant les fichiers qu'il vient d'écrire.
- Un fichier est créé avec un identifiant réservé d'avance. Une demande renvoyée après une panne ne crée pas de doublon.
- Les documents Google restent hors des workspaces : leur réécriture depuis un `.docx` perdrait de la mise en forme et des commentaires.
- Délier le compte garde les emplacements des workspaces. Ils s'ouvrent de nouveau une fois le même compte relié.

## 5. Couverture des critères d'acceptation



| Critère | Phase | Test |
|---|---|---|
| AC-01 Affiliation | 1 | Test de service sur l'ordre des règles, l'email non vérifié et l'absence de règle |
| AC-02 Choix du modèle | 1 | Test HTTP : catalogue effectif, puis appel direct au modèle interdit |
| AC-03 Authentification LLM | 1 | Faux fournisseur qui enregistre l'en-tête reçu, jeton expiré non renouvelable |
| AC-04 Confidentialité | 2 | Deux utilisateurs, même nom de workspace, appels directs croisés |
| AC-05 Publication et concurrence | 2 | Panne injectée dans le connecteur, lot rejoué, lot au bail périmé |
| AC-06 Lecture préalable | 3 et 4 | `write_file`, redirection, sortie de plugin après une modification humaine |
| AC-07 Compaction | 4 | Extension de résumé en erreur, contexte trop long |
| AC-08 Interaction | 4 | Double soumission concurrente de la même réponse |
| AC-09 Révocation d'un outil | 4 | Faux plugin qui compte ses appels |
| AC-10 Isolation et panne | 4 | Plugin qui journalise ses entrées, puis plugin qui plante |
| AC-11 Arrêt d'un appel distant | 4 | Plugin lent à effet externe, annulation |
| AC-12 Extensibilité | 4 | Exemple construit avec les seuls SDK |
| AC-13 Recette | 5 | Playwright, `web/e2e/recette.spec.ts` : parcours CSV sur deux contextes de navigateur, modèle retiré |

## 6. Décisions prises par défaut

La spécification laisse cinq décisions ouvertes. Pour avancer, je fixe des valeurs provisoires, toutes modifiables par configuration.

1. IdP certifié en premier : Gitea en OIDC. Protocole LLM : API compatible OpenAI par genai. Le jeton utilisateur s'obtient par un flux OAuth2 dédié à chaque fournisseur LLM.
2. Quotas initiaux : 10 s par script, 1 000 commandes, 256 Kio de sortie par flux, 16 Mio par fichier, 5 000 fichiers et 256 Mio par workspace, 8 Mio d'entrée et de sortie par appel de plugin, 30 s par appel de plugin.
3. Superviseur de plugins : même hôte Linux que le serveur. L'opérateur approuve binaires et empreintes par fichiers déposés sur le disque.
4. Récupération administrateur : variable `LIGHTNESS_BOOTSTRAP_ADMINS`.
5. Navigateurs de recette : Chromium et Firefox récents sur ordinateur.

### Décisions prises pendant la phase 4

- Une interaction naît sur le serveur, quand le modèle appelle un outil qu'une extension déclare de type `interaction`. L'extension ne fait que la rendre. Sans elle, la demande reste, et le noyau l'affiche lui-même.
- Le schéma d'une réponse se calcule sur le serveur à la création de la demande. Le manifeste donne un schéma fixe, où `{"$args": "/choices/*/id"}` reprend des valeurs des arguments de l'appel, ou désigne l'argument qui porte le schéma (`response_schema_from`). Le navigateur ne fournit donc jamais le schéma qui le contrôle.
- Un tour qui attend une réponse survit à la reconnexion. Un tour `running` sans onglet reste interrompu, comme avant. Depuis la version 0.33.2, un pas en cours ou dont la réponse n'est arrivée nulle part fait exception.
- Le résumé d'une extension passe par le navigateur, puisque l'extension y tourne. L'onglet demande au serveur ce qu'il y a à résumer, l'extension propose, le serveur vérifie la coupe, la taille et le résultat. Un refus ne laisse rien : l'étape suivante applique la stratégie native.
- Les fichiers d'une extension sont publics, à une adresse qui contient l'empreinte du paquet. Un cadre isolé n'a pas d'origine, donc il charge ses scripts sans cookie de session. Ce sont des fichiers de code approuvés par l'administrateur, sans donnée d'utilisateur.
- Avant d'appeler un plugin, le serveur écrit une ligne d'invocation. Un appel à effet externe coupé en route, ou redemandé sans résultat enregistré, reçoit le résultat « état inconnu » et n'est jamais relancé.
- Une « destination approuvée » est une liste que l'opérateur donne dans le descripteur du plugin. Un outil à effet externe sans destination approuvée ne s'exécute pas. La confirmation de l'utilisateur est exigée à chaque appel et tracée dans l'audit.
- Un plugin tourne sans aucun réseau : espace de noms réseau vide, filtre seccomp qui interdit `connect`, Landlock limité à son répertoire de travail. Un outil à effet externe ne peut donc rien transmettre en V1, même avec une destination approuvée. Le contrôle (destination, confirmation, état inconnu) est en place et testé avec des plugins d'exemple. Ouvrir une sortie vers les destinations approuvées demande un relais de sortie, qui reste à écrire.
- Sans droits root, un plugin garde l'utilisateur du serveur et ses groupes. L'isolation repose alors sur les espaces de noms, seccomp et Landlock. Le compte dédié n'a pas été essayé, faute de root sur le poste de développement.
- Le droit d'exposer un outil serveur au shell existe dans les politiques, mais la V1 n'expose aucun outil serveur au shell. Le droit reste donc sans effet, ce qui respecte « désactivé par défaut ».
- Un fichier produit par un plugin revient à l'onglet, qui l'écrit avec l'acteur `plugin` par une opération `write_bytes` du module WASM. Tant que l'utilisateur ne l'enregistre pas, il n'existe que dans l'onglet.

## 7. Risques suivis

| Risque | Parade |
|---|---|
| Délégation OIDC vers le fournisseur LLM | Test avec un faux IdP dès la phase 1, puis essai sur un couple réel Gitea et relais compatible OpenAI |
| Trou dans le *write after read* | La garde est sous `vfs.FileSystem`, seul chemin d'écriture du shell. Le test de couverture échoue si hardness ajoute une méthode de mutation |
| Révision partielle visible | Objets adressés par contenu, pointeur de révision avancé en une transaction, pannes injectées dans la suite de conformité |
| Isolation des plugins impossible sur l'hôte | Le superviseur teste les contrôles et refuse de démarrer. La documentation liste les prérequis du noyau Linux |
| Extension Web qui sort de son bac | Iframe sans origine, CSP sans réseau, test qui tente d'atteindre `parent.document` et `fetch` |
| Dépôt hardness sans tag | Levé : `go.mod` épingle `v0.13.0` |
| Description d'outil MCP qui détourne l'agent | Instantané approuvé par l'administrateur, suspension au moindre changement, description bornée en taille |
| Serveur MCP utilisé pour atteindre le réseau interne | Garde sur les adresses résolues, redirections refusées, liste d'hôtes tenue par l'opérateur |
| Identité usurpée auprès d'un serveur MCP | Assertion signée à audience et durée bornées, arguments imposés hors de portée du modèle |
| Conditions de Google sur les outils d'IA qui indexent Drive : passage par leur serveur MCP exigé à partir du 1er février 2027, hors usage interne d'une organisation Workspace | Choix de l'API REST assumé et documenté pour l'opérateur. Seul le connecteur `gdrive` serait à remplacer |
| Évolution de la spécification MCP | Usage limité à `tools/list` et `tools/call`, sans session, par le SDK officiel |
| Emplacement personnel utilisé pour atteindre le réseau interne | Garde sur l'adresse réellement connectée, à chaque connexion, HTTPS seul, redirections hors origine refusées, liste d'hôtes tenue par l'opérateur |
