import { createContext } from "preact";
import { useContext, useEffect, useState } from "preact/hooks";
import type { Controller } from "./controller";

export const ControllerContext = createContext<Controller | null>(null);

/** The controller, and a render of the component each time it changes. */
export function useController(): Controller {
  const controller = useContext(ControllerContext);
  if (!controller) throw new Error("no controller");
  const [, setVersion] = useState(0);
  useEffect(() => controller.subscribe(() => setVersion((n) => n + 1)), [controller]);
  return controller;
}

export function useMediaQuery(query: string): boolean {
  const [matches, setMatches] = useState(() => typeof matchMedia === "function" && matchMedia(query).matches);
  useEffect(() => {
    const list = matchMedia(query);
    const update = () => setMatches(list.matches);
    update();
    list.addEventListener("change", update);
    return () => list.removeEventListener("change", update);
  }, [query]);
  return matches;
}
