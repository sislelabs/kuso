import { describe, expect, it } from "vitest";
import { cases } from "@/test/cases";
import { fileProblem, isMasked, MAX_FILE_BYTES, type FileDraft } from "./files";

const content = (path: string, text = "x", mode = ""): FileDraft => ({ kind: "content", path, mode, content: text });

describe("fileProblem", () => {
  it("accepts ordinary files", () => {
    expect(fileProblem(content("/etc/nginx/nginx.conf"))).toBeUndefined();
    expect(fileProblem(content("/app/.env", "", "0755"))).toBeUndefined();
    expect(fileProblem({ kind: "secret", path: "/etc/tls.key", mode: "0440", secretKey: "TLS_KEY" })).toBeUndefined();
  });
  it("refuses the path", () => cases(["etc/a", "/", "/etc/a/", "/etc//a", "/etc/../a", "/etc/./a", "/my file", "/a:b"], (p) => {
    expect(fileProblem(content(p))).toBeTruthy();
  }));
  it("refuses bad modes, secret names and large files", () => {
    expect(fileProblem(content("/a/b", "x", "777"))).toBeTruthy();
    expect(fileProblem({ kind: "secret", path: "/a/b", mode: "", secretKey: "other-secret/key" })).toBeTruthy();
    expect(fileProblem({ kind: "secret", path: "/a/b", mode: "", secretKey: "" })).toBeTruthy();
    expect(fileProblem(content("/a/b", "é".repeat(MAX_FILE_BYTES / 2 + 1)))).toBeTruthy();
  });
});

describe("isMasked", () => {
  it("knows the server's placeholder", () => {
    expect(isMasked({ path: "/a/b", content: "••••••••" })).toBe(true);
    expect(isMasked({ path: "/a/b", content: "a: 1" })).toBe(false);
    expect(isMasked({ path: "/a/b", secretKey: "K" })).toBe(false);
  });
});
