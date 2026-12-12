# Plugins serveur

Un plugin serveur est un binaire séparé qui déclare des outils et répond à leurs appels. L'agent peut appeler ces outils, comme `documents.render_pdf` qui transforme du Markdown en PDF. Le serveur lance chaque plugin avec `hashicorp/go-plugin`, vérifie l'empreinte SHA-256 du binaire et la version du contrat, l'isole, puis lui parle en gRPC sur une socket Unix.

La première partie s'adresse à l'opérateur qui déploie des plugins. La seconde s'adresse au développeur qui en écrit.

## Pour l'opérateur

### Déployer un plugin

L'opérateur dépose les binaires sur l'hôte et décrit chacun dans un fichier du dossier `LIGHTNESS_PLUGINS_DIR`. L'interface d'administration ne peut ni installer ni modifier un plugin. Elle ne fait qu'autoriser, par rôle, des outils déjà déployés.

1. Construisez le binaire, de préférence statique.

   ```sh
   make plugins
   ```

   Les binaires arrivent dans `dist/plugins`, avec leurs empreintes dans `dist/plugins/SHA256SUMS`.
2. Copiez le binaire sur le serveur, dans un dossier où le compte qui fait tourner lightness ne peut pas écrire.
3. Écrivez un descripteur dans `LIGHTNESS_PLUGINS_DIR`.
4. Redémarrez lightness. Les descripteurs ne sont lus qu'au démarrage.
5. Consultez `/admin/tools`. Chaque plugin y apparaît avec son état, sa version, le début de son empreinte, ses outils et leurs effets déclarés.
6. Autorisez les outils voulus dans la politique d'un rôle, famille `server_tools_agent`, par leur identifiant qualifié.

### Descripteur

Un descripteur est un fichier `.json`, `.yaml` ou `.yml`. Les autres fichiers et les sous-dossiers sont ignorés. Un champ inconnu fait refuser le descripteur.

| Champ | Obligatoire | Effet |
|---|---|---|
| `id` | oui | Nom du plugin. Minuscules, chiffres, `-` et `_`, 64 caractères au plus. Unique dans le dossier. |
| `path` | oui | Chemin du binaire. Un chemin relatif part du dossier des descripteurs. |
| `sha256` | oui | Empreinte SHA-256 du binaire, en 64 chiffres hexadécimaux. |
| `version` | non | Version déployée, affichée dans l'administration. |
| `user` | non | Compte système du plugin, par nom ou en `uid:gid`. Voir [Compte du plugin](#compte-du-plugin). |
| `limits.cpu_seconds` | non | Temps CPU sur toute la vie du processus. Défaut 3 600. Au-delà, le noyau tue le processus, et le superviseur le relance à l'appel suivant. |
| `limits.memory_bytes` | non | Espace d'adressage (`RLIMIT_AS`). Défaut 4 Gio. Un programme Go réserve plus qu'il n'utilise, gardez au moins 1 Gio. |
| `limits.max_processes` | non | Processus et threads (`RLIMIT_NPROC`). Défaut 256. |
| `limits.max_open_files` | non | Descripteurs de fichiers. Défaut 256. |
| `limits.concurrency` | non | Appels simultanés vers le plugin. Défaut 4. |
| `destinations` | non | Destinations sortantes approuvées pour les outils à effet extérieur. Voir [Limites connues](#limites-connues). |

```yaml
# /etc/lightness/plugins/wordcount.yaml
id: wordcount
path: /opt/lightness/plugins/wordcount
sha256: 0000000000000000000000000000000000000000000000000000000000000000
version: 1.0.0
limits:
  memory_bytes: 1073741824
  concurrency: 2
```

```json
{
  "id": "render-pdf",
  "path": "/opt/lightness/plugins/render-pdf",
  "sha256": "0000000000000000000000000000000000000000000000000000000000000000",
  "version": "1.0.0"
}
```

Remplacez l'empreinte par celle du binaire déployé.

```sh
sha256sum /opt/lightness/plugins/wordcount
```

### Empreinte

L'empreinte est vérifiée sur le fichier ouvert, par le `SecureConfig` de go-plugin, et le binaire est lancé par ce même descripteur de fichier. Les octets contrôlés sont donc ceux qui s'exécutent. Un binaire dont l'empreinte diffère n'est jamais lancé. Le plugin est alors refusé avec la raison « the checksum of the binary does not match the descriptor ».

Mettre à jour un plugin, c'est remplacer le binaire, mettre à jour `sha256` et `version`, puis redémarrer lightness.

### États

- Prêt (`ready`). Le plugin tourne et ses outils sont appelables.
- Indisponible (`unavailable`). Le processus a planté ou n'a pas démarré. Le superviseur le relance à un appel suivant. Après un échec pendant un appel, il attend au moins deux secondes. Un plantage pendant un appel produit un identifiant d'incident, affiché dans l'administration et écrit dans les journaux. L'appel n'est pas rejoué.
- Refusé (`refused`). Le plugin n'est jamais lancé tel quel. Les causes sont une empreinte fausse, une version de contrat incompatible, une déclaration invalide, un nom d'outil déjà pris par un autre plugin ou une isolation impossible. Ses outils n'existent pas.

Un plugin refusé n'empêche pas le serveur de démarrer. Un dossier `LIGHTNESS_PLUGINS_DIR` illisible, lui, l'en empêche.

Le superviseur ne journalise jamais la sortie d'un plugin, qui pourrait contenir ce qu'il a reçu.

### Isolation appliquée

Sous Linux, le superviseur ne lance pas le binaire directement. Il relance son propre exécutable comme lanceur, dans de nouveaux espaces de noms. Le lanceur applique les contrôles puis se remplace par le binaire vérifié. Toutes les limites sont donc en place avant la première instruction du plugin.

- Espaces de noms réseau, PID, IPC et UTS neufs. L'espace réseau n'a pas d'interface. Tuer le plugin tue tout ce qu'il a lancé.
- Limites `rlimit` du descripteur, plus `RLIMIT_CORE` à zéro.
- `no_new_privs`.
- Landlock. Le plugin lit et exécute son binaire et les bibliothèques système (`/lib`, `/lib64`, `/usr/lib`, `/usr/lib64`, `/etc/ld.so.cache`), lit et écrit son répertoire de travail et quelques périphériques, et rien d'autre. Selon la version de Landlock du noyau, les connexions TCP, les sockets Unix abstraites et les signaux hors du domaine sont aussi refusés.
- Un filtre seccomp qui interdit `connect`, les sockets Unix en datagramme et `io_uring`.
- Un environnement vidé. Le plugin ne reçoit que les variables de la poignée de main de go-plugin et `TMPDIR`.
- Un répertoire de travail éphémère, créé sous `TMPDIR` et supprimé à l'arrêt du plugin.

Au démarrage, le superviseur lance une sonde qui applique ces contrôles et vérifie de l'intérieur qu'ils tiennent. Elle contrôle les limites, l'absence d'interface réseau, l'échec d'une connexion sortante, le filtre seccomp, le répertoire de travail et l'environnement. Si un contrôle manque, le plugin est refusé avec la raison « isolation cannot be applied ».

### Prérequis de l'hôte

- Linux sur amd64 ou arm64. Le filtre seccomp n'existe que pour ces deux architectures. Ailleurs qu'en Linux, aucun contrôle n'existe et les plugins ne tournent qu'en mode développement.
- Landlock actif dans le noyau, c'est-à-dire présent dans `/sys/kernel/security/lsm`.
- Si lightness ne tourne pas en root, les espaces de noms utilisateur non privilégiés doivent être permis. Certaines distributions les restreignent par une option sysctl ou par AppArmor.
- Un `TMPDIR` court. La socket du plugin vit dans le répertoire de travail, et le chemin d'une socket Unix est limité à 107 octets. `TMPDIR` doit faire 56 caractères au plus. Au-delà, le plugin est refusé.
- Un gestionnaire de services qui laisse au processus les espaces de noms et les appels système dont il a besoin.

```sh
cat /sys/kernel/security/lsm
unshare --user --net --map-current-user true && echo "espaces de noms utilisateur disponibles"
```

### Compte du plugin

- lightness sans droits root ne peut pas changer de compte. Un descripteur avec `user` est alors refusé. Sans `user`, le plugin garde le compte du serveur et ses groupes, dans un espace de noms utilisateur. L'isolation repose sur les espaces de noms, seccomp et Landlock.
- lightness en root exige un compte dédié. Un descripteur sans `user` est refusé. Le compte ne peut pas être root.

Le fonctionnement en root avec un compte dédié n'a pas été essayé pendant le développement de la V1, faute de droits root sur le poste. Testez-le sur votre hôte avant de vous y fier.

### Mode développement

`LIGHTNESS_PLUGINS_INSECURE_DEV=true` lance un plugin même quand la sonde échoue. Le plugin tourne alors sans espace de noms et avec des limites appliquées au mieux. Il garde son compte seulement si le serveur est root. Les journaux portent un avertissement, et `/admin/tools` affiche un bandeau rouge « Sans isolation » pour chaque plugin concerné.

Ce mode ne sert qu'au développement. Ne l'activez jamais en production.

### Budgets

Chaque outil déclare un temps maximal par appel et une taille maximale pour l'entrée et pour la sortie. Le superviseur refuse un plugin dont un outil déclare plus de 10 minutes ou plus de 64 Mio. Un appel qui dépasse son budget échoue, et son résultat tardif est jeté.

Les arguments sont validés contre le schéma d'entrée de l'outil avant d'atteindre le plugin. La réponse est validée contre le schéma de sortie, quand l'outil en déclare un.

### Autorisation et confirmation

Le droit d'utiliser un outil est vérifié à chaque appel, contre la politique publiée à ce moment. Retirer un outil d'une politique le retire même à un tour déjà en cours.

Un outil qui déclare un effet extérieur (`transmit` ou `modify_external`) suit deux règles de plus.

- Sans destination approuvée dans le descripteur, il ne s'exécute pas.
- L'utilisateur doit confirmer chaque appel. La confirmation ou le refus est écrit dans le journal d'audit.

Le serveur enregistre chaque appel avant de le lancer. Un appel à effet extérieur interrompu (plantage, arrêt, dépassement de délai), ou redemandé sans résultat enregistré, reçoit le résultat « état de l'action externe inconnu ». Il n'est jamais relancé.

### Limites connues

- Un plugin n'a aucun accès réseau. Un outil à effet extérieur ne peut donc rien transmettre en V1, même avec une destination approuvée. Le contrôle des destinations, de la confirmation et de l'état inconnu est en place, mais il faudrait un relais de sortie vers les destinations approuvées, qui reste à écrire.
- Le compte dédié n'est possible qu'en root, et ce cas n'a pas été essayé.
- La famille `server_tools_shell` existe dans les politiques, mais aucun outil serveur n'est exposé au shell en V1. Ce droit est sans effet.
- Le SDK prévoit des pièces jointes à un appel, mais le serveur n'en transmet aucune pour l'instant. Un plugin ne reçoit que ses arguments.
- Ajouter, retirer ou mettre à jour un plugin demande un redémarrage.

## Pour le développeur

### Le SDK

Le SDK est le module Go `github.com/bornholm/lightness/sdk/plugin`, dans `sdk/plugin`. Un plugin n'importe que ce module, jamais les paquets du serveur. Le dépôt n'a pas encore de tag. Un plugin hors du dépôt le référence par une directive `replace`, comme le fait `plugins/go.mod`.

```
require github.com/bornholm/lightness/sdk/plugin v0.0.0-00010101000000-000000000000

replace github.com/bornholm/lightness/sdk/plugin => ../lightness/sdk/plugin
```

Le contrat s'appelle `lightness.plugin.v1`. Sa version (`plugin.ContractVersion`, 1) fait partie de la poignée de main. Un serveur qui parle une autre version refuse le plugin avant tout appel.

### Un premier plugin

`plugins/examples/wordcount` est un exemple complet, construit avec le SDK seul.

```go
package main

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/bornholm/lightness/sdk/plugin"
)

func main() {
	plugin.Serve(plugin.Tool{
		Name:        "text.word_count",
		Description: "Counts the words, characters and lines of a text.",
		Input: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"text": map[string]any{"type": "string", "description": "The text to count."},
			},
			"required":             []any{"text"},
			"additionalProperties": false,
		},
		Output: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"words":      map[string]any{"type": "integer"},
				"characters": map[string]any{"type": "integer"},
				"lines":      map[string]any{"type": "integer"},
			},
			"required": []any{"words", "characters", "lines"},
		},
		Handler: func(_ context.Context, call plugin.Call) (plugin.Result, error) {
			var args struct {
				Text string `json:"text"`
			}
			if err := call.Bind(&args); err != nil {
				return plugin.Result{}, err
			}

			lines := 0
			if args.Text != "" {
				lines = strings.Count(strings.TrimSuffix(args.Text, "\n"), "\n") + 1
			}

			return plugin.JSON(map[string]int{
				"words":      len(strings.Fields(args.Text)),
				"characters": utf8.RuneCountInString(args.Text),
				"lines":      lines,
			})
		},
	})
}
```

Construisez un binaire statique, puis calculez son empreinte pour le descripteur.

```sh
cd plugins
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ../dist/plugins/ ./examples/wordcount
sha256sum ../dist/plugins/wordcount
```

Un binaire dynamique fonctionne aussi, puisque Landlock laisse lire les bibliothèques système. Un binaire statique ne dépend pas de l'hôte.

Lancé à la main, hors de lightness, le binaire affiche « This binary is a plugin » et s'arrête avec le code 1. Pour l'essayer, déployez-le sur un serveur de développement, ou écrivez un test comme ceux de `plugins/render-pdf/render_test.go`.

### Déclarer un outil

`plugin.Serve` reçoit un ou plusieurs `plugin.Tool`. Une déclaration invalide arrête le processus avec un message sur la sortie d'erreur.

| Champ | Effet |
|---|---|
| `Name` | Identifiant qualifié, des mots en minuscules joints par des points, deux au moins (`documents.render_pdf`). Le modèle le voit avec des `_` à la place des points. |
| `Description` | Ce que l'outil fait, écrit pour le modèle. |
| `Input` | Schéma JSON des arguments. `nil` accepte tout objet. |
| `Output` | Schéma JSON du contenu JSON du résultat. `nil` pour un outil qui répond en texte. |
| `Timeout` | Budget de temps d'un appel. Défaut 30 secondes. |
| `MaxInputBytes` | Taille maximale des arguments. Défaut 1 Mio. |
| `MaxOutputBytes` | Taille maximale du résultat et de ses fichiers. Défaut 8 Mio. |
| `Effects` | Ce que l'outil fait en plus de calculer. |
| `Handler` | La fonction qui répond aux appels. |

Le serveur plafonne les budgets à 10 minutes et 64 Mio. Un outil qui déclare plus fait refuser tout son plugin.

Un nom d'outil appartient au premier plugin qui le déclare. Un second plugin qui déclare le même nom est refusé.

### Effets déclarés

| Effet | Constante | Sens |
|---|---|---|
| `read` | `plugin.EffectRead` | L'outil lit des données hors de l'appel. |
| `transmit` | `plugin.EffectTransmit` | L'outil envoie des données hors du serveur. |
| `modify_external` | `plugin.EffectModifyExternal` | L'outil modifie un système extérieur. |

Un outil qui ne déclare aucun effet ne fait que calculer sur ce qu'il reçoit. Le serveur ne sait rien d'autre de l'outil que ce qu'il déclare. Un effet non déclaré est donc un effet que l'outil ne doit pas avoir. `transmit` et `modify_external` déclenchent la confirmation humaine et l'exigence d'une destination approuvée. Rappel, en V1 un plugin n'a pas de réseau.

### Répondre à un appel

Le `Handler` reçoit un `plugin.Call`. Il contient le nom de l'outil, les arguments déjà validés contre `Input`, et un identifiant de corrélation opaque, qui relie l'appel aux journaux du serveur. `call.Bind(&v)` décode les arguments.

Le résultat est un `plugin.Result`.

- `plugin.Text(s)` répond en texte.
- `plugin.JSON(v)` répond en JSON. Si l'outil déclare `Output`, la réponse doit le respecter.
- `Files` ajoute des fichiers produits.

Une erreur renvoyée par le `Handler` est montrée au modèle comme l'échec de l'outil. Elle ne doit rien contenir que le modèle ne doive pas lire. Le contexte est annulé quand l'utilisateur arrête le tour ou que le budget de temps expire. Un long calcul doit le surveiller, comme le fait `plugins/render-pdf/main.go`.

Le plugin ne reçoit ni jeton, ni identifiant d'utilisateur, ni chemin de stockage, ni l'environnement du serveur. Il n'écrit que dans son répertoire de travail éphémère, qui est aussi `TMPDIR`.

### Fichiers produits

Un fichier produit a un nom, un type de média et un contenu. Le nom est un nom simple, sans `/`, `\` ni caractère nul, de 255 octets au plus. Le type de média doit être valide. Le serveur refuse un résultat qui ne respecte pas ces règles.

```go
result, err := plugin.JSON(map[string]any{"file": name, "pages": pages, "bytes": len(pdf)})
if err != nil {
	return plugin.Result{}, err
}
result.Files = []plugin.File{{Name: name, MediaType: "application/pdf", Content: pdf}}

return result, nil
```

Le fichier ne va pas directement dans le workspace. Il revient à l'onglet qui a lancé le tour, qui le propose à l'utilisateur. S'il l'enregistre, l'écriture passe par la garde du module WebAssembly avec l'acteur `plugin`. Un fichier existant n'est remplacé que si l'agent en a lu la version actuelle. Tant que l'utilisateur n'enregistre pas, le fichier n'existe que dans l'onglet. Du fichier, le modèle ne reçoit qu'une mention, avec son nom, son type et sa taille.

### L'outil de référence

`plugins/render-pdf` fournit `documents.render_pdf`. Il reçoit du Markdown (titres, paragraphes, listes, gras, italique, code, tableaux simples), un titre facultatif et un format de page, et renvoie un PDF. Il est écrit en Go pur, ne lit aucun fichier, n'ouvre aucune connexion et ne déclare aucun effet. Son budget est de 30 secondes, 1 Mio d'entrée environ et 32 Mio de sortie.

### Régénérer le contrat

Le code gRPC de `sdk/plugin/pluginv1` est commité. Pour le régénérer après une modification de `sdk/plugin/proto/lightness/plugin/v1/plugin.proto`, installez `protoc`, puis lancez `make proto`.

```sh
make proto
```

Cette cible installe d'abord `protoc-gen-go` et `protoc-gen-go-grpc` dans `GOPATH/bin`.
