import type { QueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { friendlyApiError } from "@/features/projects/names";
import { restoreTrash, type BinnedItem } from "./api";
import { timeLeft } from "./restorable";

// toastDeleted reports a delete. One that went to the recycle bin says so
// and offers Restore right there; one deleted for good says deleted.
// usedBy names what still points at a deleted service's address.
export function toastDeleted({ what, binned, qc, usedBy = "" }: { what: string; binned: BinnedItem | null; qc: QueryClient; usedBy?: string }): void {
  const stillUsed = usedBy ? `Still using its address: ${usedBy}. Those values are not changed.` : "";
  if (!binned) {
    if (stillUsed) toast.warning(`${what} deleted`, { description: stillUsed, duration: 15_000 });
    else toast.success(`${what} deleted`);
    return;
  }
  const left = timeLeft(binned.purgeAt);
  const restorable = left ? `Restorable from Project settings → Recycle bin (${left}).` : "";
  (stillUsed ? toast.warning : toast.success)(`${what} moved to the recycle bin`, {
    description: [restorable, stillUsed].filter(Boolean).join(" ") || undefined,
    duration: stillUsed ? 15_000 : 10_000,
    action: {
      label: "Restore",
      onClick: () => {
        restoreTrash(binned.project, binned.id).then(
          () => {
            void qc.invalidateQueries({ queryKey: ["projects"] });
            void qc.invalidateQueries({ queryKey: ["trash"] });
            toast.success(`${what} restored`);
          },
          (e: unknown) => toast.error(friendlyApiError(e, `Couldn't restore ${what}`)),
        );
      },
    },
  });
}
