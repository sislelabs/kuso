import { describe, expect, it } from "vitest";
import { globalKeyBlocked, type KeyTarget, type ModalQuery } from "./globalKeyGuard";

// el fakes Element.closest for an element carrying `attrs` on itself or an ancestor.
const el = (attrs: string[]): KeyTarget => ({
  closest: (selector: string) => (attrs.some((a) => selector.includes(`[${a}]`)) ? {} : null),
});
const page = (openModal: boolean): ModalQuery => ({ querySelector: () => (openModal ? {} : null) });

describe("globalKeyBlocked", () => {

  it("still ignores keys typed into a field that isn't closing", () => {
    expect(globalKeyBlocked(el([]), true, false, page(false))).toBe(true);
  });

  it("ignores keys while another modal is open, unless it's the help sheet itself", () => {
    expect(globalKeyBlocked(el([]), false, false, page(true))).toBe(true);
    expect(globalKeyBlocked(el([]), false, true, page(true))).toBe(false);
    expect(globalKeyBlocked(null, false, false, page(false))).toBe(false);
  });
});
