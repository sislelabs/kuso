"use client";

import type { ReactNode } from "react";
import { usePathname } from "next/navigation";
import { useSession } from "@/features/auth";
import { SettingsPage } from "./SettingsPage";
import { SettingsNotice } from "./SettingsSection";
import { settingsPageBlocked } from "./nav";

// The one place a settings page is withheld: the rail locks the same items,
// but a link or a typed URL skips the rail, and a page whose reads all answer
// 403 still offered its buttons.
export function SettingsGate({ children }: { children: ReactNode }) {
  const pathname = usePathname() ?? "";
  const { data } = useSession();
  const item = data ? settingsPageBlocked(pathname, data.session.permissions) : undefined;
  if (!item) return children;
  return (
    <SettingsPage title={item.title}>
      <SettingsNotice tone="neutral" title="You need more access for this page">
        Ask an instance admin to give you a role that includes it.
      </SettingsNotice>
    </SettingsPage>
  );
}
