import { afterEach, describe, expect, it } from "vitest";
import { MutationObserver, onlineManager } from "@tanstack/react-query";
import { createQueryClient } from "./query-client";

describe("createQueryClient mutations while offline", () => {
  afterEach(() => onlineManager.setOnline(true));

  it("runs the request at once instead of holding it for reconnect", async () => {
    onlineManager.setOnline(false);
    const qc = createQueryClient();
    let calls = 0;
    const observer = new MutationObserver(qc, {
      mutationFn: async () => {
        calls++;
        throw new TypeError("Failed to fetch");
      },
      onError: () => {},
    });

    const outcome = await Promise.race([
      observer.mutate().then(
        () => "resolved",
        (e: unknown) => (e instanceof TypeError ? "failed" : "other"),
      ),
      new Promise<string>((r) => setTimeout(() => r("paused"), 200)),
    ]);

    expect(outcome).toBe("failed");
    expect(calls).toBe(1);

    onlineManager.setOnline(true);
    await new Promise((r) => setTimeout(r, 50));
    expect(calls).toBe(1);
  });
});
