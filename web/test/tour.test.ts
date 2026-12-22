import { describe, expect, it } from "vitest";
import { nextStop, placeBubble, TOUR } from "../src/lib/tour";

const view = { width: 1280, height: 720 };
const bubble = { width: 340, height: 160 };

describe("nextStop", () => {
  it("goes one by one, and ends past the last", () => {
    const all = () => true;
    expect(nextStop(0, 1, all)).toBe(1);
    expect(nextStop(0, -1, all)).toBeNull();
    expect(nextStop(TOUR.length - 1, 1, all)).toBeNull();
  });

  it("skips what cannot be shown, both ways", () => {
    const shown = (i: number) => i !== 2 && i !== 3;
    expect(nextStop(1, 1, shown)).toBe(4);
    expect(nextStop(4, -1, shown)).toBe(1);
    expect(nextStop(1, 1, (i) => i < 2)).toBeNull();
  });
});

describe("placeBubble", () => {
  it("goes above the message field", () => {
    expect(placeBubble({ left: 400, top: 600, width: 800, height: 80 }, bubble, view)).toEqual({ left: 400, top: 430 });
  });

  it("goes beside a tall column", () => {
    expect(placeBubble({ left: 48, top: 40, width: 280, height: 650 }, bubble, view)).toEqual({ left: 338, top: 40 });
  });

  it("goes below what is at the top", () => {
    expect(placeBubble({ left: 1200, top: 0, width: 40, height: 40 }, bubble, view)).toEqual({ left: 932, top: 50 });
  });

  it("goes over an element that fills the window, and stays inside", () => {
    const phone = { width: 390, height: 700 };
    const place = placeBubble({ left: 0, top: 52, width: 390, height: 590 }, { width: 374, height: 180 }, phone);
    expect(place).toEqual({ left: 8, top: 452 });
  });

  it("never leaves a window smaller than itself by the top left", () => {
    expect(placeBubble({ left: 0, top: 0, width: 200, height: 100 }, bubble, { width: 200, height: 100 })).toEqual({ left: 8, top: 8 });
  });
});
