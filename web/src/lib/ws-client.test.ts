import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ReconnectingWS, type WSStatus } from "./ws-client";

// ---------------------------------------------------------------------------
// ReconnectingWS reconnect policy.
//
// The contract under test (ws-client.ts onclose handler):
//   - close code 1000 (Normal) means the server ended the stream on
//     purpose (build streams end!) and the client must NOT reconnect, or it
//     would re-ship the archive and re-fire phase=completed forever.
//   - any other close (1001 server restarting, 1006 abnormal, …) schedules a
//     reconnect with capped exponential backoff (500ms · 2^attempt, max 30s).
//   - caller-initiated close() suppresses all reconnects.
//   - maxAttempts bounds the retries.
// ---------------------------------------------------------------------------

class FakeWebSocket {
  static instances: FakeWebSocket[] = [];
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSING = 2;
  static CLOSED = 3;

  url: string;
  protocols: string[] | undefined;
  readyState = FakeWebSocket.CONNECTING;
  sent: string[] = [];
  onopen: (() => void) | null = null;
  onmessage: ((e: { data: string }) => void) | null = null;
  onclose: ((e: { code: number; reason: string }) => void) | null = null;
  onerror: (() => void) | null = null;

  constructor(url: string, protocols?: string[]) {
    this.url = url;
    this.protocols = protocols;
    FakeWebSocket.instances.push(this);
  }

  send(data: string) {
    this.sent.push(data);
  }

  // close() from the client side; the browser then fires onclose. Use
  // serverClose() in tests to simulate the server dropping/ending us.
  close() {
    this.readyState = FakeWebSocket.CLOSED;
    this.onclose?.({ code: 1000, reason: "client close" });
  }

  simulateOpen() {
    this.readyState = FakeWebSocket.OPEN;
    this.onopen?.();
  }

  serverClose(code: number, reason = "") {
    this.readyState = FakeWebSocket.CLOSED;
    this.onclose?.({ code, reason });
  }
}

function lastSocket(): FakeWebSocket {
  return FakeWebSocket.instances[FakeWebSocket.instances.length - 1];
}

function socketCount(): number {
  return FakeWebSocket.instances.length;
}

let statuses: Array<{ status: WSStatus; code?: number }>;

function makeWS(opts: { maxAttempts?: number; onFrame?: (f: unknown) => void } = {}) {
  return new ReconnectingWS({
    path: "/ws/projects/p/services/s/logs?env=production",
    onFrame: opts.onFrame ?? (() => {}),
    onStatus: (status, info) => statuses.push({ status, code: info?.code }),
    maxAttempts: opts.maxAttempts,
    protocols: () => ["kuso.ticket", "t"],
  });
}

beforeEach(() => {
  vi.useFakeTimers();
  FakeWebSocket.instances = [];
  statuses = [];
  vi.stubGlobal("WebSocket", FakeWebSocket);
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("reconnect policy", () => {

  it("asks for reconnectPath once a socket has opened", () => {
    const ws = new ReconnectingWS({
      path: "/ws/x?tail=200",
      reconnectPath: "/ws/x?tail=1000",
      onFrame: () => {},
      protocols: (path) => ["kuso.ticket", path],
    });
    ws.open();
    lastSocket().serverClose(1006);
    vi.advanceTimersByTime(500);
    expect(lastSocket().protocols?.[1]).toBe("/ws/x?tail=200");
    lastSocket().simulateOpen();
    lastSocket().serverClose(1001);
    vi.advanceTimersByTime(500);
    expect(lastSocket().url).toContain("tail=1000");
    expect(lastSocket().protocols?.[1]).toBe("/ws/x?tail=1000");
  });
});

describe("frame + send plumbing", () => {

  it("send() only writes on an OPEN socket and serializes objects", () => {
    const ws = makeWS();
    ws.open();
    ws.send("dropped"); // still CONNECTING — silently dropped
    expect(lastSocket().sent).toEqual([]);

    lastSocket().simulateOpen();
    ws.send("plain");
    ws.send({ cmd: "resize", cols: 80 });
    expect(lastSocket().sent).toEqual(["plain", JSON.stringify({ cmd: "resize", cols: 80 })]);
  });
});

describe("refused upgrades (401/403/429 all surface as 1006 before open)", () => {
  function makeProbed(probe: () => Promise<"retry" | "stop">, maxHandshakeFailures?: number) {
    return new ReconnectingWS({
      path: "/ws/x",
      onFrame: () => {},
      onStatus: (status, info) => statuses.push({ status, code: info?.code, ...(info?.gaveUp ? { gaveUp: true } : {}) } as { status: WSStatus; code?: number }),
      onHandshakeFailure: probe,
      maxHandshakeFailures,
      protocols: () => ["kuso.ticket", "t"],
    });
  }

  it("keeps backing off while the probe says retry, then gives up after the cap", async () => {
    const probe = vi.fn(async () => "retry" as const);
    const ws = makeProbed(probe, 3);
    ws.open();
    for (let i = 0; i < 3; i++) {
      lastSocket().serverClose(1006);
      await vi.advanceTimersByTimeAsync(60_000);
    }
    await vi.advanceTimersByTimeAsync(600_000);
    expect(probe).toHaveBeenCalledTimes(2);
    expect(socketCount()).toBe(3);
    expect(statuses.at(-1)).toEqual({ status: "closed", code: 1006, gaveUp: true });
  });

  it("a socket that opened and then dropped is a normal reconnect, not a probe", async () => {
    const probe = vi.fn(async () => "stop" as const);
    const ws = makeProbed(probe);
    ws.open();
    lastSocket().simulateOpen();
    lastSocket().serverClose(1006);
    await vi.advanceTimersByTimeAsync(500);
    expect(probe).not.toHaveBeenCalled();
    expect(socketCount()).toBe(2);
  });
});

describe("ticket auth", () => {
  it("presents a fresh ticket in the subprotocol on every attempt", async () => {
    let n = 0;
    const ws = new ReconnectingWS({
      path: "/ws/projects/p/services/s/logs?env=production",
      onFrame: () => {},
      protocols: async (path) => ["kuso.ticket", `${path}-${++n}`],
    });
    ws.open();
    await vi.advanceTimersByTimeAsync(0);
    expect(lastSocket().protocols).toEqual(["kuso.ticket", "/ws/projects/p/services/s/logs?env=production-1"]);
    lastSocket().serverClose(1006);
    await vi.advanceTimersByTimeAsync(500);
    expect(socketCount()).toBe(2);
    expect(lastSocket().protocols?.[1]).toMatch(/-2$/);
  });

  it("a failed ticket mint counts as a refused handshake", async () => {
    const probe = vi.fn(async () => "stop" as const);
    const ws = new ReconnectingWS({
      path: "/ws/x",
      onFrame: () => {},
      onHandshakeFailure: probe,
      protocols: async () => {
        throw new Error("401");
      },
    });
    ws.open();
    await vi.runAllTimersAsync();
    expect(probe).toHaveBeenCalledTimes(1);
    expect(socketCount()).toBe(0);
  });
});

describe("caller close()", () => {
  it("detaches handlers so the dead socket can't report into the next session", () => {
    const frames: unknown[] = [];
    const ws = makeWS({ onFrame: (f) => frames.push(f) });
    ws.open();
    const sock = lastSocket();
    sock.simulateOpen();
    const before = statuses.length;
    ws.close();
    sock.onmessage?.({ data: JSON.stringify({ late: true }) });
    expect(statuses.length).toBe(before);
    expect(frames).toEqual([]);
  });
});

describe("idle timeout", () => {
  function makeIdleWS() {
    return new ReconnectingWS({
      path: "/ws/projects/p/services/s/logs?env=production",
      onFrame: () => {},
      onStatus: (status, info) => statuses.push({ status, code: info?.code }),
      protocols: () => ["kuso.ticket", "t"],
      idleTimeoutMs: 60_000,
    });
  }

  it("reconnects a socket that stays open but silent", () => {
    const ws = makeIdleWS();
    ws.open();
    const first = lastSocket();
    first.simulateOpen();

    vi.advanceTimersByTime(59_999);
    expect(socketCount()).toBe(1);
    vi.advanceTimersByTime(1);
    expect(first.readyState).toBe(FakeWebSocket.CLOSED);
    expect(statuses.at(-1)).toEqual({ status: "closed", code: 4000 });

    vi.advanceTimersByTime(500);
    expect(socketCount()).toBe(2);
  });

  it("keeps a socket that receives heartbeats", () => {
    const ws = makeIdleWS();
    ws.open();
    lastSocket().simulateOpen();
    for (let i = 0; i < 6; i++) {
      vi.advanceTimersByTime(20_000);
      lastSocket().onmessage?.({ data: JSON.stringify({ type: "ping" }) });
    }
    expect(socketCount()).toBe(1);
    expect(statuses.at(-1)?.status).toBe("open");
  });
});
