# Échelle de notation : un quatrième type de bloc (AC-12)

Cet exemple ajoute à lightness un bloc que le noyau ne connaît pas : une note de 1 à 5 avec un commentaire facultatif. Il n'utilise que le SDK public (`@lightness/extension-sdk`) et ne touche à aucun fichier du noyau.

Contenu du paquet :

- `manifest.json` : l'outil `ask`, de type `interaction`, bloquant, et le schéma de la réponse (`score` entier de 1 à 5, `comment` facultatif). Le serveur valide chaque réponse contre ce schéma ; une réponse invalide ne reprend pas le tour.
- `index.html`, `main.js`, `rating.css` : la page du cadre. `main.js` se connecte à l'hôte, rend la demande avec `onInteraction("ask", …)` et répond avec `answer(…)`.
- `lightness-sdk.js` : le SDK construit, ajouté au paquet par `extensions/build.sh`.

Pour l'ajouter à une instance :

1. `make extensions` produit `dist/extensions/rating.zip` (ou, à la main : copier `sdk/extension/dist/index.js` en `lightness-sdk.js` à côté de `main.js`, puis zipper le contenu du dossier, `manifest.json` à la racine).
2. Dans `/admin/extensions`, installer le zip, puis approuver sa capacité `interactions`.
3. Dans la politique du rôle concerné, ajouter `rating` à `extensions.allow`. Les autres rôles ne voient ni le bloc ni l'outil `rating_ask`.

Le modèle voit alors l'outil `rating_ask`. Si l'extension est retirée ou désactivée, les demandes déjà posées restent dans la conversation : le noyau les affiche avec son rendu de secours et permet d'annuler celle qui attend.

Avec le serveur de développement, le mot « notation » dans un message déclenche l'outil.
