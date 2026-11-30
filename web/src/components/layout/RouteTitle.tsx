"use client";

import { useEffect } from "react";
import { usePathname, useSearchParams } from "next/navigation";
import { routeTitle } from "@/lib/route-title";

// RouteTitle names every page (tabs, history, and the route announcer,
// which reads document.title after a navigation).
export function RouteTitle() {
  const pathname = usePathname() ?? "/";
  const search = useSearchParams();
  const title = routeTitle(pathname, search?.get("service") ?? search?.get("addon")) ?? "Page not found · kuso";

  useEffect(() => {
    const apply = () => {
      if (document.title !== title) document.title = title;
    };
    apply();
    // Next re-inserts the layout's static <title> as page metadata arrives.
    const mo = new MutationObserver(apply);
    mo.observe(document.head, { childList: true, subtree: true, characterData: true });
    return () => mo.disconnect();
  }, [title]);

  return null;
}
