"use client";

// ServiceTerminalPanel — an interactive xterm.js shell into one of a
// service's pods, backed by the kuso server's terminal WebSocket
// (GET /ws/projects/{p}/services/{s}/terminal). The server proxies a
// `kubectl exec`-equivalent stream so the browser needs no cluster
// credentials.
//
// Wire protocol (see server-go terminal_ws.go):
//   client→server: plain-text frame = stdin; {"resize":{cols,rows}} = TTY resize
//   server→client: binary frame = raw stdout/stderr
//
// We use a raw WebSocket (not the ReconnectingWS wrapper): a shell
// session is stateful — silently reconnecting would drop the user
// into a fresh shell mid-command, which is worse than a clear
// "session ended" message.

import { useEffect, useRef, useState } from "react";
import { Terminal } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import "@xterm/xterm/css/xterm.css";
import { Moon, RefreshCw, Sun, TerminalSquare } from "lucide-react";
import { toast } from "sonner";
import { toastError } from "@/lib/errors";
import { Button } from "@/components/ui/button";
import { useWakeService } from "@/features/services";
import { useCanOnProject, Perms } from "@/features/auth";
import { wsTicketProtocols } from "@/lib/ws-client";

type Status = "connecting" | "open" | "closed";

export function ServiceTerminalPanel({
  project,
  service,
  env = "production",
  blocked,
  wakeEnv,
}: {
  project: string;
  service: string;
  env?: string;
  // No pod to exec into. The WS would 503 before the upgrade, which
  // the browser only reports as "connection closed", so don't connect.
  blocked?: "asleep" | "stopped";
  // The wake endpoint's ?env= for this env; undefined = production.
  wakeEnv?: string;
}) {
  const hostRef = useRef<HTMLDivElement | null>(null);
  const [status, setStatus] = useState<Status>("connecting");
  // sessionKey is bumped by "New session" to tear down + remount.
  const [sessionKey, setSessionKey] = useState(0);
  const wake = useWakeService(project, service);
  const canWrite = useCanOnProject(project, Perms.Deploy);

  useEffect(() => {
    if (blocked) return;
    const host = hostRef.current;
    if (!host) return;

    setStatus("connecting");
    // xterm paints on canvas and needs concrete colours, so resolve the
    // theme tokens here.
    const css = getComputedStyle(document.documentElement);
    const consoleBg = css.getPropertyValue("--console-bg").trim() || "black";
    const consoleFg = css.getPropertyValue("--console-fg").trim() || "white";
    const term = new Terminal({
      cursorBlink: true,
      // A readable row buffer plus a live region for new output; without
      // it the canvas is all a screen reader gets.
      screenReaderMode: true,
      fontSize: 13,
      fontFamily:
        "ui-monospace, SFMono-Regular, Menlo, Consolas, 'Liberation Mono', monospace",
      theme: {
        background: consoleBg,
        foreground: consoleFg,
        cursor: consoleFg,
      },
    });
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.open(host);
    fit.fit();

    const proto = window.location.protocol === "https:" ? "wss:" : "ws:";
    const path = `/ws/projects/${encodeURIComponent(project)}/services/${encodeURIComponent(service)}/terminal`;
    const url = `${proto}//${window.location.host}${path}?env=${encodeURIComponent(env)}`;
    // The socket opens once a one-time ticket is minted (the server
    // refuses a browser upgrade that only carries the session cookie).
    let ws: WebSocket | null = null;
    let disposed = false;

    const sendResize = () => {
      if (ws && ws.readyState === WebSocket.OPEN) {
        ws.send(JSON.stringify({ resize: { cols: term.cols, rows: term.rows } }));
      }
    };

    const attach = (sock: WebSocket) => {
      sock.binaryType = "arraybuffer";
      sock.onopen = () => {
        setStatus("open");
        // Push the initial terminal size so the pod's shell wraps
        // correctly from the first prompt.
        sendResize();
        term.focus();
      };
      sock.onmessage = (e) => {
        if (typeof e.data === "string") {
          term.write(e.data);
        } else {
          term.write(new Uint8Array(e.data as ArrayBuffer));
        }
      };
      sock.onclose = (e) => {
        setStatus("closed");
        if (e.code !== 1000) {
          term.write(
            `\r\n\x1b[33m[kuso] connection closed${e.reason ? ": " + e.reason : ""}\x1b[0m\r\n`,
          );
        }
      };
      sock.onerror = () => setStatus("closed");
    };
    wsTicketProtocols(path).then(
      (protocols) => {
        if (disposed) return;
        ws = new WebSocket(url, protocols);
        attach(ws);
      },
      () => {
        if (disposed) return;
        setStatus("closed");
        term.write("\r\n\x1b[33m[kuso] couldn't open a session (sign in again?)\x1b[0m\r\n");
      },
    );

    // Keystrokes → stdin.
    const dataDisp = term.onData((d) => {
      if (ws && ws.readyState === WebSocket.OPEN) ws.send(d);
    });
    // Terminal resize → fit + notify the pod's TTY.
    const resizeDisp = term.onResize(() => sendResize());

    const onWindowResize = () => {
      try {
        fit.fit();
      } catch {
        // host may be detached mid-teardown — ignore
      }
    };
    window.addEventListener("resize", onWindowResize);
    // ResizeObserver catches the overlay panel growing/shrinking even
    // when the window itself doesn't change.
    const ro = new ResizeObserver(() => onWindowResize());
    ro.observe(host);

    return () => {
      window.removeEventListener("resize", onWindowResize);
      ro.disconnect();
      dataDisp.dispose();
      resizeDisp.dispose();
      // Detach before closing: the old socket's onclose fires after a
      // "New session" remount and would mark the new session "closed"
      // and write into this disposed terminal.
      disposed = true;
      if (ws) {
        ws.onopen = null;
        ws.onmessage = null;
        ws.onclose = null;
        ws.onerror = null;
        ws.close();
      }
      term.dispose();
    };
  }, [project, service, env, sessionKey, blocked]);

  if (blocked) {
    const onWake = async () => {
      try {
        await wake.mutateAsync(wakeEnv);
        toast.success(`Waking ${service}`);
      } catch (e) {
        toastError(e, "Wake failed");
      }
    };
    return (
      <div className="flex flex-col items-center gap-3 rounded-xl border border-dashed border-[var(--border-default)] bg-[var(--bg-secondary)]/60 px-4 py-10 text-center">
        <Moon className="h-5 w-5 text-[var(--text-tertiary)]" />
        <p className="text-sm text-[var(--text-secondary)]">
          {blocked === "stopped" ? "Service is stopped" : "Service is asleep"}
        </p>
        {blocked === "asleep" ? (
          <Button
            size="sm"
            variant="outline"
            disabled={wake.isPending || !canWrite}
            onClick={onWake}
            title={canWrite ? undefined : "Requires editor access on this project"}
          >
            <Sun className="h-3.5 w-3.5" /> {wake.isPending ? "Waking…" : "Wake"}
          </Button>
        ) : (
          <p className="font-mono text-xs text-[var(--text-tertiary)]">
            {blocked === "stopped" ? "Start it from the header to open a shell." : "It wakes on the next request."}
          </p>
        )}
      </div>
    );
  }

  return (
    <div className="space-y-2">
      <div className="flex items-center justify-between">
        <div className="flex items-center gap-2 text-xs text-[var(--text-secondary)]">
          <TerminalSquare className="h-3.5 w-3.5 text-[var(--text-tertiary)]" />
          <span className="font-mono">
            sh · {service} · {env}
          </span>
          <span
            className={
              "ml-1 inline-flex items-center gap-1 font-mono text-xs " +
              (status === "open"
                ? "text-[var(--success)]"
                : status === "connecting"
                  ? "text-[var(--warning)]"
                  : "text-[var(--text-tertiary)]")
            }
          >
            ● {status}
          </span>
        </div>
        <Button
          size="sm"
          variant="ghost"
          onClick={() => setSessionKey((k) => k + 1)}
          title="Start a fresh shell session"
        >
          <RefreshCw className="h-3.5 w-3.5" /> New session
        </Button>
      </div>
      <div
        ref={hostRef}
        className="h-[420px] w-full overflow-hidden rounded-md border border-[var(--border-subtle)] bg-[var(--console-bg)] p-2"
      />
      <p className="text-xs text-[var(--text-tertiary)]">
        Interactive shell in a running instance of the service. Requires the admin role
        (a shell can read every secret via the environment). The session
        ends when you leave this tab.
      </p>
    </div>
  );
}
