"use client";

import { useEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { ReconnectingWS, type WSStatus } from "@/lib/ws-client";
import { ApiError } from "@/lib/api-client";
import { getProfile } from "@/features/auth/api";
import { sessionQueryKey } from "@/features/auth";

export interface LogFrame {
  type: "log" | "ping" | "phase" | "error" | "notice";
  pod?: string;
  stream?: string;
  line?: string;
  ts?: string;
  value?: string;
  message?: string;
}

export interface LogLine {
  // Monotonic per-stream id: a stable React key that survives the
  // MAX_LINES slice (index keys shift every row once the cap kicks in).
  id: number;
  pod: string;
  line: string;
  ts: string;
  stream?: string;
  // The frame carried no real timestamp: older servers stamp every frame
  // with the second they read it (no fraction), so the whole replayed
  // backlog shares one instant. `ts` is then only the arrival time.
  approx?: boolean;
  // Replayed backlog from such a server: written before the socket
  // connected, so even the arrival time says nothing. `ts` is "".
  backlog?: boolean;
}

// After a connect, a server without log timestamps sends the ?tail=N
// backlog as one burst. The burst is over once the stream has been
// quiet this long (or after REPLAY_MAX_MS, for a chatty service).
const REPLAY_QUIET_MS = 400;
const REPLAY_MAX_MS = 3_000;

// The server sends a ping frame every 20s (logs/stream.go); three missed
// ones mean the connection is gone even though the socket looks open.
const STREAM_IDLE_MS = 60_000;

// hasPreciseTimestamp: kubelet stamps are RFC3339Nano with a fraction;
// the old server's receipt stamp is whole-second RFC3339.
export function hasPreciseTimestamp(ts: string | undefined): boolean {
  return !!ts && /T\d\d:\d\d:\d\d\.\d/.test(ts);
}

// connection is the reader-facing state of the stream: "reconnecting"
// while the socket backs off after a drop, "ended" after a clean
// end-of-stream, "failed" once retries gave up.
export type StreamConnection = "connecting" | "live" | "reconnecting" | "ended" | "failed";

export interface UseLogStreamResult {
  lines: LogLine[];
  phase: string | null;
  status: WSStatus;
  connection: StreamConnection;
  error: string | null;
  notice: string | null;
  clear: () => void;
  // Tears the socket down and opens a fresh one immediately.
  reconnect: () => void;
}

const MAX_LINES = 10_000;

// The most lines per pod the server replays on connect. A reconnect asks
// for all of them, so what was logged while the socket was down isn't cut
// to the opening tail; createReplayFilter drops the part already shown.
export const MAX_TAIL = 1000;

// streamEnded: the server's own end-of-stream frame. A phase with a pod is
// that pod's state ("Completed" for one replica of many).
export function streamEnded(f: { type: string; pod?: string; value?: string }): boolean {
  return f.type === "notice" || (f.type === "phase" && !f.pod && f.value === "completed");
}

// createReplayFilter drops lines a reconnect replays. Every new socket
// asks for the same ?tail=N, so after a drop the server re-sends up to
// N lines per pod we already have. Kube log timestamps are per-pod
// monotonic, so a line older than the newest one seen for its pod is a
// replay; a line at exactly that instant is a replay only if its text
// was already seen at that instant. Lines without a timestamp pass.
export function createReplayFilter(): (l: { pod: string; ts?: string; line: string }) => boolean {
  const last = new Map<string, { ms: number; seen: Set<string> }>();
  return (l) => {
    if (!l.ts) return true;
    const ms = Date.parse(l.ts);
    if (Number.isNaN(ms)) return true;
    // Sub-millisecond part of RFC3339Nano so same-ms lines still order.
    const frac = /\.(\d+)/.exec(l.ts)?.[1] ?? "";
    const key = frac.padEnd(9, "0") + "\u0000" + l.line;
    const cur = last.get(l.pod);
    if (!cur || ms > cur.ms) {
      last.set(l.pod, { ms, seen: new Set([key]) });
      return true;
    }
    if (ms < cur.ms) return false;
    if (cur.seen.has(key)) return false;
    cur.seen.add(key);
    return true;
  };
}

export function useLogStream(
  project: string,
  service: string,
  env = "production",
  tail = 200
): UseLogStreamResult {
  const [lines, setLines] = useState<LogLine[]>([]);
  const [phase, setPhase] = useState<string | null>(null);
  const [status, setStatus] = useState<WSStatus>("connecting");
  const [connection, setConnection] = useState<StreamConnection>("connecting");
  const [nonce, setNonce] = useState(0);
  const [error, setError] = useState<string | null>(null);
  // notice is an informational end-of-stream message (e.g. an expired
  // build log), shown in place of the log body rather than as an error.
  const [notice, setNotice] = useState<string | null>(null);
  const wsRef = useRef<ReconnectingWS<LogFrame> | null>(null);

  const qc = useQueryClient();

  useEffect(() => {
    if (!project || !service) return;
    setLines([]);
    setError(null);
    setNotice(null);
    setStatus("connecting");
    setConnection("connecting");
    let everOpened = false;

    const accept = createReplayFilter();
    let nextId = 0;
    let lastArrival = 0;
    // Set while the post-connect backlog burst is still arriving.
    let replaying = false;
    let replayQuiet: ReturnType<typeof setTimeout> | null = null;
    let replayCap: ReturnType<typeof setTimeout> | null = null;
    const endReplay = () => {
      replaying = false;
      if (replayQuiet !== null) clearTimeout(replayQuiet);
      if (replayCap !== null) clearTimeout(replayCap);
      replayQuiet = replayCap = null;
    };
    const startReplay = () => {
      endReplay();
      replaying = true;
      replayQuiet = setTimeout(endReplay, REPLAY_QUIET_MS);
      replayCap = setTimeout(endReplay, REPLAY_MAX_MS);
    };
    // Frames arrive in bursts (a 200-line backfill, a chatty build).
    // Buffer them and commit every ~50ms instead of one state update +
    // full-array copy per line.
    let pending: LogLine[] = [];
    let timer: ReturnType<typeof setTimeout> | null = null;
    const flush = () => {
      timer = null;
      if (pending.length === 0) return;
      const batch = pending;
      pending = [];
      setLines((prev) => {
        const next = prev.length + batch.length > MAX_LINES
          ? prev.concat(batch).slice(-MAX_LINES)
          : prev.concat(batch);
        return next;
      });
    };

    const path = `/ws/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/logs?env=${encodeURIComponent(env)}&tail=`;
    // A run has one pod, and its archived output names the run instead.
    const onePod = env.startsWith("run:");
    const ws = new ReconnectingWS<LogFrame>({
      path: path + tail,
      reconnectPath: path + MAX_TAIL,
      idleTimeoutMs: STREAM_IDLE_MS,
      onStatus: (s, info) => {
        setStatus(s);
        if (s === "open") {
          everOpened = true;
          startReplay();
          setError(null);
          setConnection("live");
          return;
        }
        if (info?.gaveUp) {
          setError("can't connect to the log stream");
          setConnection("failed");
          return;
        }
        if (s === "closed" && info?.code === 1000) {
          // Clean server close: ReconnectingWS won't retry it.
          setConnection("ended");
          return;
        }
        if (s === "connecting") {
          setConnection(everOpened ? "reconnecting" : "connecting");
          return;
        }
        // error / abnormal close: the wrapper is backing off and will
        // retry on its own.
        setConnection("reconnecting");
        setError(null);
      },
      // A refused upgrade looks like any other drop. Ask the API whether
      // the session is still good: if not, stop retrying and let the
      // session query bounce the user to /login.
      onHandshakeFailure: async () => {
        try {
          await getProfile();
          return "retry";
        } catch (e) {
          if (e instanceof ApiError && e.status === 401) {
            void qc.invalidateQueries({ queryKey: sessionQueryKey });
            return "stop";
          }
          return "retry";
        }
      },
      onFrame: (f) => {
        if (f.type === "log") {
          const l = {
            pod: f.pod ?? "",
            line: f.line ?? "",
            ts: f.ts,
            stream: f.stream,
          };
          if (!accept(onePod ? { ...l, pod: "" } : l)) return;
          const approx = !hasPreciseTimestamp(l.ts);
          let ts = l.ts ?? "";
          let backlog = false;
          if (approx && replaying) {
            // No time at all rather than a made-up one.
            backlog = true;
            ts = "";
            if (replayQuiet !== null) clearTimeout(replayQuiet);
            replayQuiet = setTimeout(endReplay, REPLAY_QUIET_MS);
          } else if (approx) {
            // Arrival time, never earlier than the previous line's
            // (wall-clock steps can't reorder the column), unlike the
            // server's shared whole-second stamp.
            lastArrival = Math.max(Date.now(), lastArrival);
            ts = new Date(lastArrival).toISOString();
          }
          pending.push({ ...l, id: nextId++, ts, approx, backlog });
          if (timer === null) timer = setTimeout(flush, 50);
        } else if (f.type === "phase" && f.value) {
          setPhase(f.value);
        } else if (f.type === "error") {
          setError(f.message ?? "stream error");
        } else if (f.type === "notice") {
          setNotice(f.message ?? "");
        }
        // ping is ignored — its purpose is keep-alive
        if (streamEnded(f)) {
          ws.close();
          setStatus("closed");
          setConnection("ended");
        }
      },
    });
    wsRef.current = ws;
    ws.open();

    return () => {
      ws.close();
      endReplay();
      if (timer !== null) clearTimeout(timer);
      wsRef.current = null;
    };
  }, [project, service, env, tail, qc, nonce]);

  return {
    lines,
    phase,
    status,
    connection,
    error,
    notice,
    clear: () => setLines([]),
    reconnect: () => setNonce((n) => n + 1),
  };
}
