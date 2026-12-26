import { useEffect, useRef, useState } from "preact/hooks";
import { Icon, type IconName } from "./Icon";

/** An entry of a menu: something to do, or a link when href is set. */
export interface MenuEntry {
  label: string;
  icon?: IconName;
  title?: string;
  onSelect?: () => void;
  href?: string;
  download?: boolean;
  disabled?: boolean;
  danger?: boolean;
  /** For an entry that stays on or off. */
  pressed?: boolean;
}

/**
 * A button that shows a short list of actions under it. It closes when one
 * is picked, when the focus leaves it, and with Escape, which gives the
 * focus back to the button.
 */
export function Menu({ id, label, icon, entries, small }: { id: string; label: string; icon: IconName; entries: MenuEntry[]; small?: boolean }) {
  const [open, setOpen] = useState(false);
  const toggle = useRef<HTMLButtonElement>(null);
  const box = useRef<HTMLDivElement>(null);
  // Safari gives no focus to a button one touches: a press outside has to
  // close the menu too.
  useEffect(() => {
    if (!open) return;
    const onPress = (e: PointerEvent) => {
      if (!box.current?.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener("pointerdown", onPress);
    return () => document.removeEventListener("pointerdown", onPress);
  }, [open]);
  return (
    <div
      ref={box}
      class="menu"
      onKeyDown={(e) => {
        if (e.key !== "Escape" || !open) return;
        e.preventDefault();
        setOpen(false);
        toggle.current?.focus();
      }}
      onFocusOut={(e) => {
        const next = e.relatedTarget as Node | null;
        if (!next || !(e.currentTarget as HTMLElement).contains(next)) setOpen(false);
      }}
    >
      <button
        ref={toggle}
        type="button"
        class="btn ghost icon"
        aria-expanded={open}
        aria-controls={id}
        aria-label={label}
        title={small ? undefined : label}
        onClick={() => setOpen(!open)}
      >
        <Icon name={icon} />
      </button>
      <div class="menu-list" id={id} hidden={!open}>
        {entries.map((entry) => {
          const inside = (
            <>
              {entry.icon && <Icon name={entry.icon} />}
              <span>{entry.label}</span>
              {entry.pressed && <Icon name="check" />}
            </>
          );
          if (entry.href)
            return (
              <a key={entry.label} class="menu-entry" href={entry.href} download={entry.download} title={entry.title} onClick={() => setOpen(false)}>
                {inside}
              </a>
            );
          return (
            <button
              key={entry.label}
              type="button"
              class={entry.danger ? "menu-entry danger" : "menu-entry"}
              disabled={entry.disabled}
              title={entry.title}
              aria-pressed={entry.pressed}
              onClick={() => {
                setOpen(false);
                entry.onSelect?.();
              }}
            >
              {inside}
            </button>
          );
        })}
      </div>
    </div>
  );
}
