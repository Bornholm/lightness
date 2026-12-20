import type { RefObject } from "preact";
import { useLayoutEffect } from "preact/hooks";

/** The most lines a field shows before it scrolls. */
export const MAX_FIELD_LINES = 7;

/**
 * fit gives a text area the height of its text, up to lines lines and its
 * padding: past that it scrolls. The scroll bar is taken away while it
 * measures, so that it does not narrow the text.
 */
function fit(area: HTMLTextAreaElement, lines: number) {
  const style = getComputedStyle(area);
  const line = parseFloat(style.lineHeight) || 24;
  const max = lines * line + parseFloat(style.paddingTop) + parseFloat(style.paddingBottom);
  area.style.overflowY = "hidden";
  area.style.height = "auto";
  const height = area.scrollHeight;
  area.style.height = `${Math.min(height, max)}px`;
  area.style.overflowY = height > max ? "auto" : "hidden";
}

/**
 * useAutoGrow keeps a text area as tall as its text, up to lines lines. It
 * measures again when the value changes, and when the width of the field
 * does: the same text wraps on more lines in a narrower field.
 */
export function useAutoGrow(ref: RefObject<HTMLTextAreaElement | null>, value: string, lines = MAX_FIELD_LINES) {
  useLayoutEffect(() => {
    if (ref.current) fit(ref.current, lines);
  }, [ref, value, lines]);

  useLayoutEffect(() => {
    const area = ref.current;
    if (!area || typeof ResizeObserver === "undefined") return;
    // Only a change of width calls for a new measure: the height is ours.
    let width = area.clientWidth;
    const observer = new ResizeObserver(() => {
      if (area.clientWidth === width) return;
      width = area.clientWidth;
      fit(area, lines);
    });
    observer.observe(area);
    return () => observer.disconnect();
  }, [ref, lines]);
}
