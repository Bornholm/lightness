import { useEffect, useLayoutEffect, useRef, useState } from "preact/hooks";
import { type Box, nextStop, placeBubble, TOUR, type TourView } from "../lib/tour";

function anchorOf(index: number): HTMLElement | null {
  return document.querySelector<HTMLElement>(`[data-tour="${TOUR[index]!.anchor}"]`);
}

/** The ring stands a little off its element, inside the window. */
function ringStyle(box: Box) {
  const left = Math.max(box.left - 4, 0);
  const top = Math.max(box.top - 4, 0);
  const width = Math.min(box.left + box.width + 4, innerWidth) - left;
  const height = Math.min(box.top + box.height + 4, innerHeight) - top;
  return { left: `${left}px`, top: `${top}px`, width: `${width}px`, height: `${height}px` };
}

/**
 * The tour of the workspace: a bubble beside each part, in turn. It does not
 * block the page. It takes the focus when it opens, and gives it back when it
 * ends. show puts a part on screen before the bubble speaks of it.
 */
export function Tour({ narrow, show, onEnd }: { narrow: boolean; show: (view: TourView) => void; onEnd: () => void }) {
  const [index, setIndex] = useState(0);
  const [boxes, setBoxes] = useState<{ anchor: Box; bubble: { left: number; top: number } } | null>(null);
  const bubble = useRef<HTMLDivElement>(null);
  const before = useRef<Element | null>(null);
  const direction = useRef<1 | -1>(1);
  const stop = TOUR[index]!;

  // Anchors stay in the page while hidden: a part shown by its stop counts.
  const reachable = (i: number) => anchorOf(i) !== null;
  const previous = nextStop(index, -1, reachable);
  const next = nextStop(index, 1, reachable);

  const go = (to: number, step: 1 | -1) => {
    direction.current = step;
    setIndex(to);
  };

  const end = () => {
    onEnd();
    const back = before.current;
    const target = back instanceof HTMLElement && back !== document.body && back.isConnected ? back : document.querySelector<HTMLElement>('[data-tour="message"] textarea');
    // After the render that puts the page back as it was.
    setTimeout(() => target?.focus());
  };

  // Before the effects below, which move the focus too.
  useLayoutEffect(() => {
    before.current = document.activeElement;
    bubble.current?.focus();
  }, []);

  useLayoutEffect(() => {
    if (stop.view) show(stop.view);
    // A button that went away with the stop took the focus with it.
    if (document.activeElement === document.body) bubble.current?.focus();
  }, [index]);

  // The bubble follows its element: the window, the splitters and the
  // keyboard of a phone all move it.
  useLayoutEffect(() => {
    let frame = 0;
    let missing = 0;
    let last = "";
    const measure = () => {
      frame = requestAnimationFrame(measure);
      const box = anchorOf(index)?.getBoundingClientRect();
      const self = bubble.current?.getBoundingClientRect();
      if (!box || !self || box.width === 0 || box.height === 0) {
        // Half a second without its element: an extension took its place, or
        // it is folded away. The tour goes on without this stop.
        if (++missing > 30) {
          const other = nextStop(index, direction.current, (i) => anchorOf(i) !== null);
          if (other === null) end();
          else setIndex(other);
        }
        return;
      }
      missing = 0;
      const key = [box.left, box.top, box.width, box.height, self.width, self.height, innerWidth, innerHeight].join();
      if (key === last) return;
      last = key;
      const anchor = { left: box.left, top: box.top, width: box.width, height: box.height };
      setBoxes({ anchor, bubble: placeBubble(anchor, self, { width: innerWidth, height: innerHeight }) });
    };
    measure();
    return () => cancelAnimationFrame(frame);
  }, [index, narrow]);

  // Escape ends the tour from anywhere, unless a list or a field used it.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || e.defaultPrevented) return;
      e.preventDefault();
      end();
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  });

  return (
    <>
      {boxes && <div class="tour-ring" aria-hidden="true" style={ringStyle(boxes.anchor)} />}
      <div
        class="tour"
        ref={bubble}
        role="dialog"
        aria-modal="false"
        aria-labelledby="tour-title"
        aria-describedby="tour-text"
        tabIndex={-1}
        // Transparent until it has a place: hidden, it could not take the focus.
        style={boxes ? { left: `${boxes.bubble.left}px`, top: `${boxes.bubble.top}px` } : { opacity: 0 }}
      >
        <div aria-live="polite">
          <h2 id="tour-title">{stop.title}</h2>
          <p id="tour-text">{(narrow && stop.narrowText) || stop.text}</p>
        </div>
        <div class="tour-foot">
          <span class="muted">
            {index + 1} sur {TOUR.length}
          </span>
          <div class="spacer" />
          {next !== null && (
            <button type="button" class="btn ghost small" onClick={end}>
              Passer
            </button>
          )}
          {previous !== null && (
            <button type="button" class="btn small" onClick={() => go(previous, -1)}>
              Précédent
            </button>
          )}
          <button type="button" class="btn primary small" onClick={() => (next === null ? end() : go(next, 1))}>
            {next === null ? "Terminer" : "Suivant"}
          </button>
        </div>
      </div>
    </>
  );
}
