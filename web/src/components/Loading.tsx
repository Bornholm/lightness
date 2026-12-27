import { useController } from "../app/hooks";
import type { LoadStep } from "../app/controller";
import { formatSize } from "./Files";
import { Icon } from "./Icon";

type Mark = "done" | "busy" | "waiting";

const ORDER: LoadStep[] = ["session", "files", "shell"];
const SAID: Record<LoadStep, string> = {
  session: "Ouverture du workspace…",
  files: "Chargement des fichiers…",
  shell: "Démarrage de l'environnement…",
};

/**
 * What opening a workspace waits for. The server draws the same three lines
 * before the script is there (WorkspaceApp).
 */
export function Loading() {
  const c = useController();
  const { step, files, shellBytes, shellReady } = c.loading;
  const size = c.config.shellSize ?? 0;
  const mark = (of: LoadStep): Mark => {
    const past = ORDER.indexOf(step) - ORDER.indexOf(of);
    return past > 0 ? "done" : past === 0 ? "busy" : "waiting";
  };

  // The shell downloads while the server and the files are on their way.
  const early = mark("shell") === "waiting";
  const coming = shellBytes > 0 && !shellReady;
  let bytes = "";
  if (coming) bytes = size ? `${formatSize(shellBytes)} sur ${formatSize(size)}` : formatSize(shellBytes);
  else if (early && shellReady) bytes = "Téléchargé";

  return (
    <div class="ws-loading">
      <div class="load">
        <p class="load-name">{c.config.name}</p>
        <ol class="load-steps">
          <Line mark={mark("session")} label="Workspace" />
          <Line mark={mark("files")} label="Fichiers" detail={files && files.total > 0 ? `${files.done} sur ${files.total}` : ""} />
          <Line mark={early && coming ? "busy" : mark("shell")} label="Environnement" detail={bytes} />
        </ol>
        <p class="sr-only" role="status">
          {SAID[step]}
        </p>
      </div>
    </div>
  );
}

function Line({ mark, label, detail }: { mark: Mark; label: string; detail?: string }) {
  return (
    <li data-mark={mark}>
      {mark === "busy" ? (
        <span class="spin">
          <Icon name="spinner" />
        </span>
      ) : mark === "done" ? (
        <Icon name="check" />
      ) : (
        <span class="load-todo" />
      )}
      <span>{label}</span>
      {detail && <span class="load-detail">{detail}</span>}
    </li>
  );
}
