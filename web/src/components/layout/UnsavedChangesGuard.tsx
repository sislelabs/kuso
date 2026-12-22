"use client";

import { useEffect, useRef, useState } from "react";
import { usePathname, useRouter } from "next/navigation";
import { UnsavedChangesDialog } from "@/components/service/overlay/leaveGuard";
import { useSession } from "@/features/auth/hooks";
import { discardGuarded, guardedLabels, hasGuardedEdits, leavesPage, setDraftOwner, setLeavePrompt, setPopStateHandler } from "@/lib/unsaved-guard";

// The Navigation API, where the browser has it, says how far a Back or Forward
// went. history-index stands in elsewhere.
interface NavigationLike extends EventTarget {
  currentEntry: { index: number } | null;
}
const navigationAPI = (): NavigationLike | undefined => (window as unknown as { navigation?: NavigationLike }).navigation;

// UnsavedChangesGuard asks before unsaved settings edits are lost. The App
// Router can't block a navigation, so this gets to the click and to popstate
// before Next does.
export function UnsavedChangesGuard() {
  const router = useRouter();
  const userId = useSession().data?.user.id ?? "";
  const [proceed, setProceed] = useState<(() => void) | null>(null);
  const pathname = usePathname();
  const routerRef = useRef(router);
  // The page on screen: at popstate the URL has already moved off it.
  const pathRef = useRef(pathname);
  useEffect(() => {
    routerRef.current = router;
    pathRef.current = pathname;
  });

  useEffect(() => setDraftOwner(userId), [userId]);

  useEffect(() => {
    const askFirst = (go: () => void) => setProceed(() => go);
    setLeavePrompt(askFirst);

    const onUnload = (e: BeforeUnloadEvent) => {
      if (!hasGuardedEdits()) return;
      e.preventDefault();
      // Chrome < 119 needs returnValue set.
      e.returnValue = "";
    };

    const onClick = (e: MouseEvent) => {
      if (!hasGuardedEdits() || e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
      const a = e.target instanceof Element ? e.target.closest<HTMLAnchorElement>("a[href]") : null;
      if (!a || (a.target && a.target !== "_self") || a.hasAttribute("download")) return;
      if (!leavesPage(window.location.href, a.href)) return;
      e.preventDefault();
      e.stopPropagation();
      const to = new URL(a.href);
      askFirst(() => routerRef.current.push(to.pathname + to.search + to.hash));
    };

    let index = navigationAPI()?.currentEntry?.index;
    let from = index;
    const onEntryChange = () => {
      from = index;
      index = navigationAPI()?.currentEntry?.index;
    };
    // The next popstate is this guard's own: undoing the move, or making it.
    let own: "undo" | "leave" | null = null;
    const onPopState = (e: PopStateEvent, moved: number | undefined) => {
      const mine = own;
      own = null;
      if (mine === "leave") return;
      if (mine === "undo") {
        e.stopImmediatePropagation();
        return;
      }
      if (!hasGuardedEdits() || !leavesPage(new URL(pathRef.current, window.location.origin).href, window.location.href)) return;
      e.stopImmediatePropagation();
      const delta = (index !== undefined && from !== undefined ? index - from : moved) || -1;
      own = "undo";
      window.history.go(-delta);
      askFirst(() => {
        own = "leave";
        window.history.go(delta);
      });
    };

    window.addEventListener("beforeunload", onUnload);
    window.addEventListener("click", onClick, true);
    setPopStateHandler(onPopState);
    navigationAPI()?.addEventListener("currententrychange", onEntryChange);
    return () => {
      setLeavePrompt(null);
      window.removeEventListener("beforeunload", onUnload);
      window.removeEventListener("click", onClick, true);
      setPopStateHandler(null);
      navigationAPI()?.removeEventListener("currententrychange", onEntryChange);
    };
  }, []);

  return (
    <UnsavedChangesDialog
      open={proceed !== null}
      verb="leaving"
      sections={proceed ? guardedLabels() : []}
      canSave={false}
      saving={false}
      onKeep={() => setProceed(null)}
      onDiscard={() => {
        discardGuarded();
        setProceed(null);
        proceed?.();
      }}
      onSave={() => undefined}
    />
  );
}
