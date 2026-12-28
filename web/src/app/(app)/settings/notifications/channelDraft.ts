// What a channel form keeps in sessionStorage while the user signs in again.

export const CHANNEL_DRAFT_KEY = "notification-channel";

export interface ChannelDraft<F extends { cfg: Record<string, string> }> {
  id: string | null;
  form: Partial<F>;
  // An edited connection secret stayed behind and has to be typed again.
  secretsDropped: boolean;
}

// An allowlist, so a new config key stays out of storage until someone
// decides it is no secret. A webhook URL is one: it carries its token.
const STORABLE_CONFIG = new Set(["chatId", "host", "port", "username", "from", "to"]);

export function channelDraft<F extends { cfg: Record<string, string> }>(
  id: string | null,
  form: F,
  base: F,
): ChannelDraft<F> {
  const changed = Object.entries(form).filter(
    ([k, v]) => k !== "cfg" && JSON.stringify(v) !== JSON.stringify(base[k as keyof F]),
  );
  const cfg: Record<string, string> = {};
  let secretsDropped = false;
  for (const key of new Set([...Object.keys(form.cfg), ...Object.keys(base.cfg)])) {
    const value = form.cfg[key] ?? "";
    if (value === (base.cfg[key] ?? "")) continue;
    if (STORABLE_CONFIG.has(key)) cfg[key] = value;
    else secretsDropped = true;
  }
  return { id, form: { ...Object.fromEntries(changed), cfg } as Partial<F>, secretsDropped };
}
