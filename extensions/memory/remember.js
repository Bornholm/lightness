// The command /remember of the conversation.

/**
 * /remember <fact>: the agent saves the fact as a memory, by the rules of
 * its instructions. Without a fact, the command says what to type.
 */
export function remember(args) {
  const fact = String(args ?? "").trim();
  if (!fact) return { notice: "Écrivez ce que l'agent doit retenir après /remember, par exemple : /remember les montants sont en euros hors taxes." };
  return {
    notice: "Demandé à l'agent : il enregistre ce souvenir et vous le dit.",
    prompt: `Remember this, as a memory of this workspace, following your rules on memory: ${fact}`,
  };
}
