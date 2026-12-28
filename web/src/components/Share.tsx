import { useEffect, useRef, useState } from "preact/hooks";
import { useController } from "../app/hooks";
import type { ShareOptions } from "../lib/types";
import { daysLabel, shareDurations } from "../lib/share";
import { Icon } from "./Icon";

/** What to share: the conversation, or a file by its path. */
export type ShareTarget = { kind: "conversation" } | { kind: "file"; path: string };

/** The dialog that makes a public link, open as long as it is mounted. */
export function ShareDialog({ target, onClose }: { target: ShareTarget; onClose: () => void }) {
  const c = useController();
  const dialog = useRef<HTMLDialogElement>(null);
  const link = useRef<HTMLInputElement>(null);
  const [options, setOptions] = useState<ShareOptions | null>(null);
  const [title, setTitle] = useState(c.workspace.name);
  const [days, setDays] = useState(0);
  const [made, setMade] = useState<{ url: string; expires_at: string } | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [copied, setCopied] = useState(false);

  useEffect(() => {
    dialog.current?.showModal();
    c.api
      .shareOptions()
      .then((o) => {
        setOptions(o);
        setDays(o.default_days);
      })
      .catch((err) => setError((err as Error).message));
  }, []);
  useEffect(() => link.current?.select(), [made]);

  const conversation = target.kind === "conversation";
  const names = options?.restricted.map((n) => `« ${n} »`).join(", ");
  const refused = conversation && !!options?.restricted.length;

  const create = async (event: Event) => {
    event.preventDefault();
    setBusy(true);
    setError("");
    try {
      const share = await c.api.share(target.kind === "file" ? { kind: "file", path: target.path, days } : { kind: "conversation", title, days });
      setMade({ ...share, url: new URL(share.url, location.origin).href });
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setBusy(false);
    }
  };

  const copy = async () => {
    try {
      await navigator.clipboard.writeText(made!.url);
      setCopied(true);
    } catch {
      // No clipboard outside HTTPS: the link is selected, to copy by hand.
      link.current?.select();
    }
  };

  return (
    <dialog class="layer" ref={dialog} aria-labelledby="share-title" onClose={onClose} onClick={(e) => e.target === dialog.current && dialog.current?.close()}>
      <form class="layer-form" onSubmit={create}>
        <div class="layer-head">
          <h2 id="share-title">{conversation ? "Partager la conversation" : "Partager le fichier"}</h2>
          <button type="button" class="btn ghost icon" aria-label="Fermer" onClick={() => dialog.current?.close()}>
            <Icon name="close" />
          </button>
        </div>
        <div class="layer-body">
          {made ? (
            <>
              <p role="status">Le lien est prêt. Il expire le {new Date(made.expires_at).toLocaleString("fr-FR", { dateStyle: "long", timeStyle: "short" })}.</p>
              <div class="share-link">
                <input ref={link} type="text" readOnly value={made.url} aria-label="Lien public" />
                <button type="button" class="btn icon" aria-label={copied ? "Lien copié" : "Copier le lien"} title={copied ? "Lien copié" : "Copier le lien"} onClick={() => void copy()}>
                  <Icon name={copied ? "check" : "copy"} />
                </button>
              </div>
              <p class="hint">
                Vous pouvez le révoquer dans <a href="/shares">Mes partages</a>.
              </p>
            </>
          ) : refused ? (
            <p class="notice warn">Cette conversation a consulté {names}, réservé à certains modèles. Elle ne peut pas être partagée.</p>
          ) : (
            <>
              <p>
                {conversation
                  ? "Toute personne qui a le lien lira vos messages et les réponses de l'agent, sans compte. Les appels d'outils n'y sont pas, mais une réponse peut citer un fichier lu : relisez-la avant. Ce qui précède la dernière remise à zéro n'y est pas non plus."
                  : `Toute personne qui a le lien lira « ${target.path.split("/").pop()} », sans compte.`}
              </p>
              <p class="hint">Le lien montre une copie faite maintenant : vos changements suivants n'y apparaissent pas.</p>
              {!conversation && !!names && (
                <p class="notice warn">La conversation a consulté {names}, réservé à certains modèles. Vérifiez que ce fichier n'en reprend rien.</p>
              )}
              {conversation && (
                <label>
                  Titre affiché
                  <input type="text" required maxLength={120} value={title} onInput={(e) => setTitle((e.target as HTMLInputElement).value)} />
                </label>
              )}
              {options && (
                <label>
                  Durée
                  <select value={String(days)} onChange={(e) => setDays(Number((e.target as HTMLSelectElement).value))}>
                    {shareDurations(options.max_days).map((d) => (
                      <option key={d} value={String(d)}>
                        {daysLabel(d)}
                      </option>
                    ))}
                  </select>
                </label>
              )}
            </>
          )}
          {error && (
            <p class="notice danger" role="alert">
              {error}
            </p>
          )}
        </div>
        {!made && !refused && (
          <div class="layer-foot">
            <button type="submit" class="btn primary" disabled={!options || busy}>
              Créer le lien
            </button>
          </div>
        )}
      </form>
    </dialog>
  );
}
