import type { ChatCommand } from "./commands";
// Shapes of the JSON the server sends and receives. See internal/http.

import type { ShellModule } from "./modules";

export type Origin = "agent" | "human" | "plugin" | "sync";

export interface FileEntry {
  sha256?: string;
  size?: number;
  mode?: number;
  dir?: boolean;
}

/** Relative path, without /home/user/, to its published content. */
export type Manifest = Record<string, FileEntry>;

export interface Workspace {
  id: string;
  name: string;
  storage_id: string;
  revision: number;
  model_id: string;
  template_key?: string;
  template_version?: number;
  used_bytes: number;
  updated_at: string;
  /** Where the workspace lives in its location. */
  folder?: string;
  /** The files of the folder come back with a synchronisation. */
  synced?: boolean;
}

/** A change of the folder, for the tab to apply and publish. */
export interface SyncChange {
  path: string;
  sha256?: string;
  size?: number;
  removed?: boolean;
  /** The path changed on both sides: the version of the folder is at path. */
  conflict_of?: string;
}

export interface SyncResult {
  enabled: boolean;
  changes: SyncChange[];
  skipped?: { path: string; reason: string }[];
  /** Set when the folder lost too many files at once: nothing is handed until confirmed. */
  removals?: number;
  files?: number;
}

export type TurnStatus = "running" | "waiting_interaction" | "interrupted" | "failed" | "done";

export interface Turn {
  id: string;
  number: number;
  status: TurnStatus;
  model_id: string;
  provider_id: string;
  error?: string;
}

export type ToolSide = "local" | "server" | "interaction";
export type ToolStatus = "ok" | "error" | "refused" | "interrupted" | "unknown";

export interface ToolCall {
  id: string;
  name: string;
  arguments: string;
  side: ToolSide;
  /** The Web extension that contributed the tool, if any. */
  extension?: string;
}

export interface Message {
  id: string;
  seq: number;
  turn_id: string;
  role: "user" | "assistant" | "tool" | "system";
  content: string;
  /** What the user typed, "/name arguments", when the message is a command. */
  command?: string;
  tool_calls?: ToolCall[];
  tool_call_id?: string;
  tool_name?: string;
  tool_status?: ToolStatus;
  created_at: string;
}

export interface ToolSpec {
  name: string;
  description: string;
  parameters: Record<string, unknown>;
}

/** A tool of a server plugin or of an MCP server, as the catalog describes it. */
export interface RemoteTool {
  name: string;
  /** The plugin, or the MCP server, the tool comes from. */
  plugin: string;
  source?: "plugin" | "mcp";
  label?: string;
  effects?: string[] | null;
  /** The places the operator approved for the plugin. */
  destinations?: string[] | null;
}

export interface Tool {
  spec: ToolSpec;
  side: ToolSide;
  /** For a tool of a Web extension: its id, and the tool's own name. */
  extension?: string;
  name?: string;
  blocking?: boolean;
  /** For a tool of a server plugin. */
  remote?: RemoteTool;
  /** The tool acts outside the instance: a person confirms each call. */
  confirm?: boolean;
}

/** A file a server tool returned. It lives in the tab until it is saved. */
export interface ProducedFile {
  name: string;
  media_type: string;
  /** Base64. */
  data: string;
}

export type InteractionStatus = "pending" | "answered" | "cancelled" | "shown";

/** A structured request shown in the conversation (EXT-04). */
export interface Interaction {
  id: string;
  turn_id: string;
  call_id: string;
  extension: string;
  tool: string;
  renderer_version: string;
  blocking: boolean;
  request: unknown;
  schema?: unknown;
  response?: unknown;
  status: InteractionStatus;
  created_at?: string;
}

export interface ExtensionSlot {
  id: string;
  title: string;
  slot?: string;
  exclusive?: boolean;
}

export interface ExtensionViewer {
  id: string;
  title: string;
  suffixes: string[] | null;
}

export interface ExtensionContributions {
  tools?: { name: string; description: string; kind: "local" | "interaction"; blocking?: boolean }[] | null;
  panels?: ExtensionSlot[] | null;
  menus?: ExtensionSlot[] | null;
  actions?: ExtensionSlot[] | null;
  renderers?: { tool?: string; role?: string }[] | null;
  compaction?: boolean;
  viewers?: ExtensionViewer[] | null;
  commands?: { name: string; description: string; hint?: string }[] | null;
  instructions?: string;
  context_files?: string[] | null;
}

/** An extension the tab runs: approved, and allowed to the role. */
export interface ExtensionInfo {
  id: string;
  name: string;
  version: string;
  url: string;
  capabilities: string[] | null;
  contributions: ExtensionContributions;
  priority: number;
}

export interface CompactionRequest {
  needed: boolean;
  up_to_seq?: number;
  previous?: string;
  messages?: { role: string; content: string }[] | null;
  max_tokens?: number;
}

export interface SandboxConfig {
  timeout_ms?: number;
  max_commands?: number;
  max_output_bytes?: number;
  max_file_bytes?: number;
  max_files?: number;
  allow?: string[];
  deny?: string[];
  /** The most calls of server tools one script makes. */
  shell_tool_calls?: number;
}

export interface CatalogEntry {
  id: string;
  label: string;
  provider_id: string;
  provider_name: string;
  auth_mode: string;
  linked: boolean;
  context_window: number;
  /** The provider listed the model itself, for this user. */
  discovered?: boolean;
}

/** An object of a plugin the agent may use here, such as a collection of documents. */
export interface ObjectChoice {
  id: string;
  name: string;
  used: boolean;
  /** It belongs to the user. */
  personal?: boolean;
  /** Kept to some models: using it narrows the models of the workspace. */
  restricted?: boolean;
}

export interface WorkspaceObjects {
  kinds: { label: string; objects: ObjectChoice[] }[];
  /** No longer used, but what the agent read there still narrows the models. */
  held: string[];
}

/** What a choice of objects changes. */
export interface ObjectsState {
  workspace: Workspace;
  objects: WorkspaceObjects;
  models: CatalogEntry[];
}

export interface Session {
  workspace: Workspace;
  manifest: Manifest;
  messages: Message[];
  turn: Turn | null;
  state: { reads: Record<string, string> | null; cwd: string };
  tools: Tool[];
  sandbox: SandboxConfig;
  models: CatalogEntry[] | null;
  objects?: WorkspaceObjects | null;
  skills: unknown[] | null;
  limits: Record<string, number>;
  extensions?: ExtensionInfo[] | null;
  interactions?: Interaction[] | null;
  /** Commands of server tools the shell offers, run by the server. */
  shell_commands?: string[] | null;
  /** WebAssembly modules the page adds to the shell as commands. */
  shell_modules?: ShellModule[] | null;
  /** Where the tools of hardness are, when the server has them. */
  shell_tools?: string | null;
  /** MCP servers whose tools wait for a credential of the user. */
  mcp_connections?: { server: string; label: string }[] | null;
  /** Where the user reset or compacted the conversation. */
  marks?: Mark[] | null;
  /** The commands of the conversation the server expands. */
  commands?: ChatCommand[] | null;
  /** First messages the template suggests, with an empty conversation. */
  starters?: string[] | null;
  /** What the policies let the user make a public link of. */
  sharing?: { conversation: boolean; file: boolean } | null;
}

/** What the dialog of a public link says before it is made. */
export interface ShareOptions {
  max_days: number;
  default_days: number;
  /** Objects kept to some models the conversation holds something of. */
  restricted: string[];
}

/** A /reset or a /compact, shown after the message after_seq. */
export interface Mark {
  after_seq: number;
  kind: "reset" | "compact";
  at: string;
}

export interface Lease {
  writer: boolean;
  epoch: number;
  revision: number;
}

export interface Upsert {
  path: string;
  sha256?: string;
  size?: number;
  mode?: number;
  dir?: boolean;
  origin: Origin;
  read_version?: string;
}

export interface Removal {
  path: string;
  origin: Origin;
  read_versions?: Record<string, string>;
}

export interface Batch {
  operation_id: string;
  base_revision: number;
  lease_epoch: number;
  removed: Removal[];
  upserts: Upsert[];
}

/** What the guard of the module reports for a changed path. */
export interface Mutation {
  origin: Origin;
  read_version?: string;
}

export interface ApiErrorBody {
  code: string;
  message: string;
  rule?: string;
  reason?: string;
  provider_id?: string;
  path?: string;
  limit?: string;
}
