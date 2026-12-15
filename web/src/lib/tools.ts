// The local tools of the kernel (AGT-01), run in the shell as the agent.

import { HardnessInterrupted } from "../vendor/hardness/hardness.js";
import type { Shell } from "./shell";

/** What is sent back to the model at most, in bytes of UTF-8. */
export const MAX_TOOL_OUTPUT = 64 * 1024;

const encoder = new TextEncoder();

/** Cuts text to max bytes of UTF-8, and says so. */
export function clip(text: string, max = MAX_TOOL_OUTPUT): string {
  const bytes = encoder.encode(text);
  if (bytes.length <= max) return text;
  // A cut in the middle of a character drops that character.
  const kept = new TextDecoder("utf-8", { fatal: false }).decode(bytes.subarray(0, max)).replace(/�$/, "");
  return `${kept}\n[output cut: ${bytes.length - max} more bytes were not shown]`;
}

export interface ExecResult {
  stdout: string;
  stderr: string;
  exit_code: number;
  timed_out: boolean;
  truncated?: boolean;
  cwd: string;
}

/** Renders a shell result the way the model reads it. */
export function formatExec(result: ExecResult): string {
  const parts: string[] = [];
  if (result.stdout) parts.push(result.stdout.trimEnd());
  if (result.stderr) parts.push("[stderr]\n" + result.stderr.trimEnd());
  if (result.truncated) parts.push("[output truncated by the sandbox]");
  if (result.timed_out) parts.push("[the script ran out of time]");
  parts.push(`[exit code ${result.exit_code}]`);
  return parts.join("\n");
}

export interface ToolOutcome {
  content: string;
  status: "ok" | "error";
  /** For shell_exec, the exit code. */
  exitCode?: number;
  /** The module crashed during the call and was replaced. */
  crashed?: boolean;
  /** Paths of pictures of the workspace the result shows, such as a screenshot. */
  images?: string[];
}

export const LOCAL_TOOLS = ["shell_exec", "read_file", "write_file", "list_dir"];

function requireString(args: Record<string, unknown>, name: string): string {
  const value = args[name];
  if (typeof value !== "string") throw new Error(`missing string argument "${name}"`);
  return value;
}

/**
 * Runs one call. It throws only when the call was interrupted: every other
 * failure, a crash of the module included, is a result the model can react
 * to.
 */
export async function runLocalTool(shell: Shell, name: string, argumentsJSON: string): Promise<ToolOutcome> {
  let args: Record<string, unknown>;
  try {
    const parsed = JSON.parse(argumentsJSON || "{}");
    if (parsed === null || typeof parsed !== "object" || Array.isArray(parsed)) throw new Error();
    args = parsed;
  } catch {
    return { content: "error: the tool arguments must be a JSON object", status: "error" };
  }

  let request: Record<string, unknown>;
  try {
    switch (name) {
      case "shell_exec":
        request = { op: "exec", script: requireString(args, "script") };
        break;
      case "read_file":
        request = { op: "read_file", path: requireString(args, "path") };
        break;
      case "write_file":
        request = { op: "write_file", path: requireString(args, "path"), content: requireString(args, "content") };
        break;
      case "list_dir":
        request = { op: "list_dir", path: typeof args.path === "string" && args.path !== "" ? args.path : "." };
        break;
      default:
        return { content: `error: the tool "${name}" does not run in the browser`, status: "error" };
    }
  } catch (err) {
    return { content: `error: ${(err as Error).message}`, status: "error" };
  }

  let response: any;
  try {
    response = await shell.run(request, "agent");
  } catch (err) {
    if (err instanceof HardnessInterrupted) throw err;
    if (isCrash(err)) {
      return {
        content:
          "error: the sandbox crashed while running this call. It was restarted from the state before the call: nothing this call wrote was kept.",
        status: "error",
        crashed: true,
      };
    }
    return { content: `error: ${(err as Error).message}${binaryHint(name, (err as Error).message)}`, status: "error" };
  }

  switch (name) {
    case "shell_exec": {
      const result = response.result as ExecResult;
      return { content: clip(formatExec(result)), status: result.exit_code === 0 ? "ok" : "error", exitCode: result.exit_code };
    }
    case "read_file":
      return { content: clip(response.content ?? ""), status: "ok" };
    case "write_file":
      return { content: `wrote ${response.entry?.size ?? 0} bytes to ${response.entry?.path ?? args.path}`, status: "ok" };
    default: {
      const entries = (response.entries ?? []) as { name: string; is_dir: boolean; size: number }[];
      const lines = entries.map((e) => (e.is_dir ? `${e.name}/` : `${e.name}\t${e.size} bytes`));
      return { content: clip(lines.join("\n") || "(empty directory)"), status: "ok" };
    }
  }
}

/**
 * What to do with a file read_file cannot read: a model told only that a
 * PDF is not text sets out to decode it with the shell.
 */
export function binaryHint(name: string, message: string): string {
  if (name !== "read_file" || !/not a UTF-8 text file/.test(message)) return "";
  const pdf = /\.pdf$/i.test(message.split(":").slice(0, -1).join(":").trim());
  return pdf
    ? ". read_file and the shell read text only: read a PDF with pdf_read, if you have it."
    : ". read_file and the shell read text only, and have no tool to decode this file: ask the user for a text version.";
}

/** True for an error of the module itself rather than its answer. */
export function isCrash(err: unknown): boolean {
  return !(err instanceof Error) || /crashed|exited with code|could not start/.test(err.message);
}
