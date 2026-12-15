// The commands of the conversation: a message that starts with "/" and a
// known name runs the command instead of going to the agent.

/** Where a command comes from. */
export type CommandSource = "builtin" | "definition" | "workspace" | "extension" | "plugin";

export interface ChatCommand {
  name: string;
  description: string;
  /** What to type after the name, for the suggestions. */
  hint?: string;
  source: CommandSource;
  /** The extension or the plugin that runs it, for its own sources. */
  owner?: string;
  /** For a command of the server: it becomes a message to the agent. */
  sends?: boolean;
}

export const BUILTIN: ChatCommand[] = [
  { name: "help", description: "Liste les commandes.", source: "builtin" },
  {
    name: "compact",
    description: "Remplace la conversation par un résumé, que le modèle écrit. L'historique reste affiché.",
    source: "builtin",
  },
  {
    name: "reset",
    description: "L'agent oublie la conversation et ce qu'il a lu. L'historique reste affiché.",
    source: "builtin",
  },
];

/** The form of a name: what follows "/" up to the first space. */
const NAME = /^[a-z][a-z0-9_-]{0,62}$/;

/** A typed command: its name and what follows it. */
export interface Invocation {
  name: string;
  args: string;
}

/**
 * Reads a message as a command: "/name args". A path such as "/home/user"
 * is no command, and "//text" sends "/text" as it is.
 */
export function parseCommand(text: string): Invocation | null {
  const trimmed = text.trim();
  if (!trimmed.startsWith("/") || trimmed.startsWith("//")) return null;
  const space = trimmed.search(/\s/);
  const name = space < 0 ? trimmed.slice(1) : trimmed.slice(1, space);
  if (!NAME.test(name)) return null;
  return { name, args: space < 0 ? "" : trimmed.slice(space).trim() };
}

/** The text to send for a message that escapes its slash with "//". */
export function unescapeSlash(text: string): string {
  return text.trimStart().startsWith("//") ? text.trimStart().slice(1) : text;
}

/** The commands that complete what is typed: "/" then the start of a name. */
export function suggest(commands: ChatCommand[], text: string): ChatCommand[] {
  if (!text.startsWith("/") || /\s/.test(text) || text.startsWith("//")) return [];
  const start = text.slice(1).toLowerCase();
  return commands.filter((command) => command.name.startsWith(start));
}

/**
 * Merges the commands of every source: the first of a name wins, in the
 * order given, so the built-in commands cannot be replaced.
 */
export function mergeCommands(...lists: ChatCommand[][]): ChatCommand[] {
  const seen = new Set<string>();
  const out: ChatCommand[] = [];
  for (const list of lists) {
    for (const command of list) {
      if (!NAME.test(command.name) || seen.has(command.name)) continue;
      seen.add(command.name);
      out.push(command);
    }
  }
  return out;
}

/** What the files commands/<name>.md of a manifest are, to see them change. */
export function commandFiles(manifest: Record<string, { sha256?: string }>): string {
  return Object.keys(manifest)
    .filter((path) => path.startsWith("commands/") && path.endsWith(".md"))
    .sort()
    .map((path) => `${path}:${manifest[path]?.sha256 ?? ""}`)
    .join("\n");
}
