// Shapes of the JSON the server sends and receives. See internal/http.

export type Origin = "agent" | "human" | "plugin";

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

export type ToolSide = "local" | "server";
export type ToolStatus = "ok" | "error" | "refused" | "interrupted" | "unknown";

export interface ToolCall {
  id: string;
  name: string;
  arguments: string;
  side: ToolSide;
}

export interface Message {
  id: string;
  seq: number;
  turn_id: string;
  role: "user" | "assistant" | "tool" | "system";
  content: string;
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

export interface Tool {
  spec: ToolSpec;
  side: ToolSide;
}

export interface SandboxConfig {
  timeout_ms?: number;
  max_commands?: number;
  max_output_bytes?: number;
  max_file_bytes?: number;
  max_files?: number;
  allow?: string[];
  deny?: string[];
}

export interface CatalogEntry {
  id: string;
  label: string;
  provider_id: string;
  provider_name: string;
  auth_mode: string;
  linked: boolean;
  context_window: number;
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
  skills: unknown[] | null;
  limits: Record<string, number>;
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
