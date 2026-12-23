import { toast } from "sonner";
import { takeStashedDraft } from "./unsaved-guard";

/** The edits a form had when the session ended, if any, announced once. */
export function restoreDraft<T extends object>(source: string): Partial<T> | null {
  const stashed = takeStashedDraft<T>(source);
  if (stashed) toast("Your unsaved edits are back. Save them to keep them.");
  return stashed;
}
