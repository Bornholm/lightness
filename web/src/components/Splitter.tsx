import { useEffect, useRef, useState } from "preact/hooks";

interface Props {
  /** What the handle resizes, for the screen readers. */
  label: string;
  /** The edge of the panel the handle sits on. */
  edge: "right" | "left" | "top";
  /** The size of the panel now, in pixels. */
  size: () => number;
  /** The smallest and the largest size the panel may take now. */
  limits: () => [number, number];
  onSize: (px: number) => void;
  /** Back to the size the page chooses. */
  onReset: () => void;
}

/**
 * A handle on the edge of a panel: dragged, or moved with the arrows, it
 * resizes the panel. A double click, or Enter, gives the size back to the page.
 */
export function Splitter({ label, edge, size, limits, onSize, onReset }: Props) {
  const drag = useRef<{ start: number; from: number } | null>(null);
  const [dragging, setDragging] = useState(false);
  const [now, setNow] = useState({ value: 0, min: 0, max: 0 });

  // What the screen readers are told is measured once the panel is drawn.
  useEffect(() => {
    const [min, max] = limits();
    const next = { value: Math.round(size()), min: Math.round(min), max: Math.round(Math.max(min, max)) };
    if (next.value !== now.value || next.min !== now.min || next.max !== now.max) setNow(next);
  });

  // A vertical line resizes a width. The panel grows when its edge moves
  // away from it: to the right for a right edge, to the left or up otherwise.
  const vertical = edge !== "top";
  const sign = edge === "right" ? 1 : -1;
  const at = (event: PointerEvent) => (vertical ? event.clientX : event.clientY);
  const clamp = (px: number) => {
    const [min, max] = limits();
    return Math.round(Math.min(Math.max(px, min), Math.max(min, max)));
  };

  const onPointerDown = (event: PointerEvent) => {
    if (event.button !== 0) return;
    event.preventDefault();
    (event.currentTarget as HTMLElement).setPointerCapture(event.pointerId);
    drag.current = { start: at(event), from: size() };
    setDragging(true);
  };
  const onPointerMove = (event: PointerEvent) => {
    const d = drag.current;
    if (d) onSize(clamp(d.from + sign * (at(event) - d.start)));
  };
  const onPointerEnd = () => {
    drag.current = null;
    setDragging(false);
  };

  const onKeyDown = (event: KeyboardEvent) => {
    const step = event.shiftKey ? 64 : 16;
    const grow = vertical ? (sign > 0 ? "ArrowRight" : "ArrowLeft") : "ArrowUp";
    const shrink = vertical ? (sign > 0 ? "ArrowLeft" : "ArrowRight") : "ArrowDown";
    const [min, max] = limits();
    if (event.key === grow) onSize(clamp(size() + step));
    else if (event.key === shrink) onSize(clamp(size() - step));
    else if (event.key === "Home") onSize(clamp(min));
    else if (event.key === "End") onSize(clamp(max));
    else if (event.key === "Enter") onReset();
    else return;
    event.preventDefault();
  };

  return (
    <div
      class="splitter"
      data-edge={edge}
      data-drag={dragging ? "true" : undefined}
      role="separator"
      tabIndex={0}
      aria-label={label}
      aria-orientation={vertical ? "vertical" : "horizontal"}
      aria-valuenow={now.value}
      aria-valuemin={now.min}
      aria-valuemax={now.max}
      title="Glisser pour redimensionner, double-clic pour revenir à la taille d'origine"
      onPointerDown={onPointerDown}
      onPointerMove={onPointerMove}
      onPointerUp={onPointerEnd}
      onPointerCancel={onPointerEnd}
      onDblClick={onReset}
      onKeyDown={onKeyDown}
    />
  );
}
