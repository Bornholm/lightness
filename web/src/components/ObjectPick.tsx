import { useEffect, useRef, useState } from "preact/hooks";
import { useController } from "../app/hooks";
import { objectsLabel } from "../lib/objects";
import { Icon } from "./Icon";

/**
 * What the agent may consult, such as the collections of documents, next to
 * the model: some of them narrow the models. The choice holds for the messages
 * that follow, until it changes.
 */
export function ObjectPick() {
  const c = useController();
  const [open, setOpen] = useState(false);
  const box = useRef<HTMLDivElement>(null);
  const toggle = useRef<HTMLButtonElement>(null);
  const { kinds, held } = c.objects;

  // Safari gives no focus to a button one touches: a press outside has to
  // close the list too.
  useEffect(() => {
    if (!open) return;
    const onPress = (e: PointerEvent) => {
      if (!box.current?.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener("pointerdown", onPress);
    return () => document.removeEventListener("pointerdown", onPress);
  }, [open]);

  if (kinds.length === 0 && held.length === 0) return null;

  const objects = kinds.flatMap((kind) => kind.objects);
  const narrowed = held.length > 0 || objects.some((o) => o.used && o.restricted);
  const label = objectsLabel(c.objects);
  const busy = c.sending || c.waiting || c.commanding;

  return (
    <div
      ref={box}
      class="object-pick"
      onKeyDown={(e) => {
        if (e.key !== "Escape" || !open) return;
        e.preventDefault();
        setOpen(false);
        toggle.current?.focus();
      }}
      onFocusOut={(e) => {
        const next = e.relatedTarget as Node | null;
        if (next && !box.current?.contains(next)) setOpen(false);
      }}
    >
      <button
        ref={toggle}
        type="button"
        class="btn ghost icon"
        aria-expanded={open}
        aria-controls="object-list"
        aria-label={label}
        title={label}
        onClick={() => setOpen(!open)}
      >
        <Icon name={narrowed ? "lock" : "books"} />
      </button>
      <div id="object-list" class="object-list" role="group" aria-label="Ce que l'agent peut consulter" hidden={!open}>
        {kinds.map((kind) => (
          <fieldset key={kind.label} disabled={busy} aria-busy={c.choosing}>
            <legend>{kind.label}</legend>
            {kind.objects.map((o) => (
              <label key={o.id} class="object-choice">
                <input
                  type="checkbox"
                  checked={o.used}
                  onChange={(e) => {
                    // The box shows what the server holds: a refusal leaves it.
                    (e.currentTarget as HTMLInputElement).checked = o.used;
                    void c.chooseObject(o.id, !o.used);
                  }}
                />
                <span class="object-name">{o.name}</span>
                {o.personal ? <span class="object-note">à vous</span> : null}
                {o.restricted ? (
                  <span class="object-lock" title="Limite le choix du modèle">
                    <Icon name="lock" />
                    <span class="sr-only">Limite le choix du modèle</span>
                  </span>
                ) : null}
              </label>
            ))}
          </fieldset>
        ))}
        {busy ? <p class="object-hint">Le choix attend la fin du tour en cours.</p> : null}
        {held.length > 0 ? (
          <p class="object-hint">
            La conversation contient des extraits de « {held.join(" », « ")} » : le choix du modèle reste limité. Tapez /reset pour que l'agent les oublie. Les fichiers où il les a
            recopiés restent lisibles par tous les modèles.
          </p>
        ) : null}
      </div>
    </div>
  );
}
