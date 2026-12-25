import { describe, expect, it } from "vitest";
import { shortcutKey } from "./shortcut-key";

describe("shortcutKey", () => {
  it("maps a Cyrillic letter to the Latin key it sits on", () => {
    expect(shortcutKey({ key: "к", code: "KeyK" })).toBe("k");
    expect(shortcutKey({ key: "К", code: "KeyK" })).toBe("K");
    expect(shortcutKey({ key: "г", code: "KeyG" })).toBe("g");
  });

  it("keeps the key on a Latin layout, including other Latin layouts", () => {
    expect(shortcutKey({ key: "k", code: "KeyK" })).toBe("k");
    // AZERTY: the key in the QWERTY "Q" place types "a".
    expect(shortcutKey({ key: "a", code: "KeyQ" })).toBe("a");
    expect(shortcutKey({ key: "?", code: "Slash" })).toBe("?");
    expect(shortcutKey({ key: "Escape", code: "Escape" })).toBe("Escape");
  });
});
