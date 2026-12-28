import { expect, test } from "vitest";
import { daysLabel, shareDurations } from "../src/lib/share";

test("the durations stop at the longest the policies allow", () => {
  expect(shareDurations(30)).toEqual([1, 7, 30]);
  expect(shareDurations(10)).toEqual([1, 7, 10]);
  expect(shareDurations(1)).toEqual([1]);
  expect(daysLabel(1)).toBe("1 jour");
});
