import { describe, expect, it } from "vitest";
import { qrMatrix } from "./qr";

// "hi" as version 1-M, decoded by macOS CoreImage (CIDetectorTypeQRCode).
const HI = `111111100111101111111
100000100110101000001
101110101101101011101
101110101100101011101
101110101001101011101
100000101100101000001
111111101010101111111
000000001011100000000
101111100000101111100
011101010010100100001
001100110101010011110
111010000100000110100
111010100001010010101
000000001001111001001
111111100010101100010
100000101111111001001
101110101000100100100
101110101110100100100
101110101001010011100
100000100110000110100
111111101011010011110`;

const draw = (text: string) => qrMatrix(text)?.map((r) => r.map((d) => (d ? "1" : "0")).join("")).join("\n");

describe("qrMatrix", () => {
  it("encodes a known symbol", () => {
    expect(draw("hi")).toBe(HI);
  });

  it("fits an otpauth link and refuses what it can't hold", () => {
    expect(qrMatrix(`otpauth://totp/kuso:user?secret=${"A".repeat(32)}&issuer=kuso`)?.length).toBe(37);
    expect(qrMatrix("x".repeat(213))?.length).toBe(57);
    expect(qrMatrix("x".repeat(214))).toBeNull();
  });
});
