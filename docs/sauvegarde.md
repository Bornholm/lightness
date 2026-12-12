# Sauvegarde et restauration

Trois commandes du binaire couvrent la sauvegarde. Elles lisent la même configuration que le serveur, dans les variables `LIGHTNESS_*`. Seules `LIGHTNESS_STORAGE_DATABASE_DSN` et les secrets des emplacements de stockage leur servent.

```
lightness backup -o FICHIER
lightness restore -i FICHIER [-force]
lightness verify [-deep]
```

`lightness <commande> -h` affiche les options. Les codes de sortie sont 0 en cas de succès, 1 en cas d'échec ou de problème trouvé, 2 pour une ligne de commande incorrecte.

## Ce qu'une archive contient

Une archive est un flux tar compressé en gzip. Ses entrées viennent dans cet ordre.

1. `header.json` donne le format (`lightness-backup`), la version du format (1), la date de création, la version du schéma de la base et la liste des tables.
2. `tables/<table>/<lot>.jsonl` contient les lignes de chaque table, un objet JSON par ligne, par lots de 500.
3. `objects/<workspace>/<sha256>` contient chaque fichier que la révision courante d'un workspace actif référence, une fois par workspace et par empreinte.

La base entière est exportée, sauf les sessions. L'archive contient donc les utilisateurs, les rôles, les affiliations, les politiques, le catalogue LLM, les jetons des utilisateurs, le journal d'audit, les emplacements, les workspaces avec toutes leurs révisions, les modèles de workspace, les conversations, les skills, les interactions, et les extensions avec leurs fichiers.

```sh
tar -xzOf sauvegarde.tar.gz header.json
```

### Ce qui n'est pas sauvegardé

- Les sessions. Après une restauration, tout le monde doit se reconnecter.
- Le contenu des révisions anciennes, des téléversements en attente et des workspaces supprimés. Leurs lignes restent dans la base, mais rien de visible ne dépend de leur contenu.
- Les secrets. La base ne contient que des références `env:` et `file:`. Les fichiers et variables qu'elles désignent se sauvegardent à part.
- La clé de chiffrement des jetons (`LIGHTNESS_TOKEN_ENCRYPTION_KEY_REF`). Les jetons LLM des utilisateurs sont exportés chiffrés. Sans la même clé, ils sont illisibles et chacun doit relier son compte.
- La configuration en variables d'environnement, les binaires et les descripteurs de plugins serveur.

L'archive contient les fichiers et les conversations de tous les utilisateurs. `backup` la crée lisible par son seul propriétaire. Conservez-la comme une donnée sensible.

### Version de schéma

La version de schéma identifie la forme des lignes. Elle change quand un modèle de données change d'une façon qu'une archive ancienne ne pourrait pas charger. `restore` refuse une archive dont la version diffère de celle du binaire. Gardez donc le binaire qui a produit une archive tant que vous pourriez avoir à la restaurer.

## Sauvegarder

```sh
lightness backup -o /var/backups/lightness/lightness-$(date +%Y%m%d-%H%M).tar.gz
```

L'archive s'écrit d'abord dans un fichier temporaire du même dossier, puis prend son nom une fois complète. Une sauvegarde qui échoue ne laisse donc pas d'archive tronquée sous le nom attendu. `-o -` écrit sur la sortie standard, par exemple pour chiffrer au passage.

```sh
lightness backup -o - | age -r age1exempledecleepublique > lightness.tar.gz.age
```

Pour chaque fichier lu dans un emplacement, la taille et l'empreinte SHA-256 doivent correspondre au manifeste. Au premier écart, la commande échoue en nommant le workspace et le fichier. Une archive impossible à restaurer ne vaut pas mieux que pas d'archive.

La sauvegarde peut tourner pendant que le serveur fonctionne. Les tables ne sont pas lues dans un même instantané, mais une révision publiée ne change plus, donc ses fichiers sont encore là quand l'export les lit. Si un workspace est supprimé pendant l'export, la commande échoue. Relancez-la.

La commande ouvre la base et met son schéma à jour comme le serveur. Lancez-la avec le binaire qui sert l'instance.

## Vérifier

`verify` contrôle que les fichiers référencés par la révision courante de chaque workspace actif sont présents dans leur emplacement, avec la bonne taille. `-deep` relit en plus chaque fichier et contrôle son empreinte, ce qui coûte une lecture complète du stockage.

```sh
lightness verify -deep
```

Le rapport sort sur la sortie standard. Il liste les emplacements injoignables et les workspaces qu'ils empêchent de vérifier, puis, pour chaque workspace en défaut, les fichiers manquants, altérés ou illisibles. Il se termine par « Aucun problème détecté. » quand tout va bien, avec le code de sortie 0. Le code vaut 1 dès qu'un problème est trouvé.

Lancez `verify` après une restauration, après une mise à jour, et de temps en temps pour détecter une perte dans un emplacement.

## Restaurer

### Garde-fous

- `restore` refuse une base qui contient déjà des données. `-force` vide d'abord toutes les tables, sessions comprises, puis charge l'archive.
- L'archive doit venir de lightness, dans la version de format 1 et la version de schéma du binaire. Elle doit déclarer toutes les tables que le binaire connaît, et rien d'autre. Une ligne avec un champ inconnu est refusée plutôt que tronquée.
- Chaque fichier est écrit dans une zone provisoire de son emplacement, hashé au passage, et ne devient définitif que si son empreinte correspond.
- Les lignes sont chargées dans une seule transaction. Elle n'est validée qu'une fois tous les fichiers attendus écrits et contrôlés. Un échec laisse la base dans son état antérieur. Les fichiers déjà écrits restent dans les emplacements, où ils sont sans effet. Une nouvelle tentative les réécrit.

### Procédure

1. Arrêtez le serveur. La transaction peut tenir la base pendant toute la restauration.
2. Préparez l'environnement du serveur. Il faut la `LIGHTNESS_STORAGE_DATABASE_DSN` cible, les fichiers et variables que désignent les références de secrets des emplacements, et la clé de chiffrement des jetons.
3. Vérifiez que les emplacements décrits dans l'archive sont joignables depuis cet hôte. Les fichiers sont écrits là où la base restaurée les configure, donc dans le même répertoire pour `local-server`, le même bucket pour `s3` et la même collection pour `webdav`.
4. Lancez la restauration.

   ```sh
   lightness restore -i /var/backups/lightness/lightness-20261212-0300.tar.gz
   ```

   Sur une base qui contient déjà des données, la commande s'arrête avec le message « La base contient déjà des données. Relancez avec -force pour remplacer tout son contenu. » Relancez avec `-force` si vous voulez remplacer tout son contenu.
5. Lancez `lightness verify -deep`.
6. Démarrez le serveur. Les utilisateurs se reconnectent.

`restore` lit un fichier. Il ne lit pas l'entrée standard. Déchiffrez d'abord une archive chiffrée dans un fichier.

Pour restaurer sur un autre hôte avec un autre répertoire `local-server`, copiez le répertoire de l'archive à l'identique ou créez le chemin d'origine. La configuration d'un emplacement ne se modifie qu'une fois le serveur démarré.

## Planifier

Un exemple de script, lancé chaque nuit, qui garde quatorze archives et vérifie le stockage.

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

Avec systemd, une unité de service et un minuteur.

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

Copiez les archives hors de l'hôte. Une archive sur le même disque que la base ne protège pas contre la perte de ce disque. Essayez régulièrement une restauration complète sur une instance de test.
