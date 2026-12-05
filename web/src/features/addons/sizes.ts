import type { AddonSize } from "@/types/projects";

// Mirrors server-go addons.tinyKinds: the engines that idle well under
// tiny's 96Mi request. The server refuses tiny for every other kind.
const TINY_KINDS: readonly string[] = ["postgres", "redis", "valkey", "nats", "mailpit", "meilisearch"];

export const ADDON_SIZES: readonly AddonSize[] = ["tiny", "small", "medium", "large"];

export function isAddonSize(v: string): v is AddonSize {
  return (ADDON_SIZES as readonly string[]).includes(v);
}

// addonSizesFor lists the sizes the server accepts for an addon kind. The
// current size stays listed so the picker can always show it.
export function addonSizesFor(kind: string, current?: AddonSize): AddonSize[] {
  const tiny = TINY_KINDS.includes(kind.toLowerCase()) || current === "tiny";
  return ADDON_SIZES.filter((s) => s !== "tiny" || tiny);
}
