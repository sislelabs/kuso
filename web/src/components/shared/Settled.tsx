"use client";

import { useEffect, useRef, useState, type ReactNode } from "react";
import { useQueryClient, type QueryClient } from "@tanstack/react-query";
import { cn } from "@/lib/utils";

// How long a page waits for its slowest first load before showing what it has.
const CAP_MS = 2500;
// A query enabled by another one's answer starts within a render of it.
const QUIET_MS = 60;

const firstLoads = (qc: QueryClient) =>
  qc.isFetching({ predicate: (q) => q.state.status === "pending" && q.isActive() });

// Settled keeps a page of several independently loading sections out of view
// until their first loads are done, so a late section never pushes the ones
// below it down. The children stay mounted (their queries run); after CAP_MS
// they show in whatever state they reached.
export function Settled({ skeleton, children, className }: { skeleton: ReactNode; children: ReactNode; className?: string }) {
  const qc = useQueryClient();
  const root = useRef<HTMLDivElement>(null);
  // "checking" lasts until the children's queries had a chance to start, so a
  // warm page shows no skeleton at all.
  const [phase, setPhase] = useState<"checking" | "loading" | "shown">("checking");

  useEffect(() => {
    let quiet: number | undefined;
    const done = () => {
      unsubscribe();
      window.clearTimeout(quiet);
      window.clearTimeout(cap);
      setPhase("shown");
    };
    const check = () => {
      window.clearTimeout(quiet);
      if (firstLoads(qc) === 0) quiet = window.setTimeout(() => (firstLoads(qc) === 0 ? done() : check()), QUIET_MS);
    };
    const unsubscribe = qc.getQueryCache().subscribe(check);
    const cap = window.setTimeout(done, CAP_MS);
    if (firstLoads(qc) === 0) done();
    else {
      setPhase("loading");
      check();
    }
    return () => {
      unsubscribe();
      window.clearTimeout(quiet);
      window.clearTimeout(cap);
    };
  }, [qc]);

  // The browser looked for #target before the content was there to scroll to.
  useEffect(() => {
    if (phase !== "shown" || !window.location.hash) return;
    const id = decodeURIComponent(window.location.hash.slice(1));
    root.current?.querySelector(`#${CSS.escape(id)}`)?.scrollIntoView({ block: "start" });
  }, [phase]);

  return (
    <>
      {phase === "loading" && (
        <div aria-busy="true">
          <p role="status" className="sr-only">
            Loading…
          </p>
          {skeleton}
        </div>
      )}
      <div ref={root} className={cn(className, phase === "checking" && "invisible", phase === "loading" && "hidden")}>
        {children}
      </div>
    </>
  );
}
