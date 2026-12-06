import { cn } from "@/lib/utils";
import { nodeFocusClass } from "./nodeA11y";

// The canvas node's own button: the roving tab stop Enter/Space opens and
// Shift+F10 opens the actions menu of. It lies under the card's content as
// a sibling of the badges and the actions button rather than wrapping
// them, since a button's children can't be reached or activated on their
// own. The card it sits in needs `isolate` so it stays above the card's
// background, and its outline is the card's focus ring.
export function NodeActivator({
  id,
  focusKey,
  tabIndex,
  roleDescription,
  label,
}: {
  id: string;
  focusKey?: string;
  tabIndex?: 0 | -1;
  roleDescription: string;
  label: string;
}) {
  return (
    <div
      data-canvas-node={id}
      data-focus-key={focusKey}
      tabIndex={tabIndex ?? -1}
      role="button"
      aria-roledescription={roleDescription}
      aria-label={label}
      aria-keyshortcuts="Shift+F10"
      className={cn("absolute -inset-px -z-10 rounded-[inherit]", nodeFocusClass)}
    />
  );
}
