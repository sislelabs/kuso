import type { QueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { friendlyApiError } from "@/features/projects/names";
import { restoreTrash, type BinnedItem } from "./api";
import { timeLeft } from "./restorable";

// toastDeleted reports a delete. One that went to the recycle bin says so
// and offers Restore right there; one deleted for good says deleted.
export function toastDeleted({ what, binned, qc }: { what: string; binned: BinnedItem | null; qc: QueryClient }): void {
  if (!binned) {
    toast.success(`${what} deleted`);
    return;
  }
  const left = timeLeft(binned.purgeAt);
  toast.success(`${what} moved to the recycle bin`, {
    description: left ? `Restorable from Project settings → Recycle bin (${left}).` : undefined,
    duration: 10_000,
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
