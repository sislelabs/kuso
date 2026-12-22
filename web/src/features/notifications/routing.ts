import type { NotificationEventType } from "./api";

export interface ChannelFilter {
  events: string[] | null;
  pipelines: string[] | null;
  config?: Record<string, unknown> | null;
}

// receivesEvent mirrors wantsType in server-go/internal/notify/routing.go: a
// custom list also gets the event that ends a problem it lists, and the
// critical alerts unless the channel opted out or is limited to projects.
export function receivesEvent(c: ChannelFilter, type: string, catalogue: NotificationEventType[]): boolean {
  const events = c.events ?? [];
  if (events.length === 0 || events.includes(type)) return true;
  if (catalogue.some((t) => t.closedBy === type && events.includes(t.type))) return true;
  const critical = catalogue.find((t) => t.type === type)?.alwaysSent;
  return !!critical && (c.pipelines ?? []).length === 0 && c.config?.skipCritical !== true;
}

// missedPages are the events that ping by default and never reach the channel.
export function missedPages(c: ChannelFilter, catalogue: NotificationEventType[]): NotificationEventType[] {
  return catalogue.filter((t) => t.defaultMention !== "" && !receivesEvent(c, t.type, catalogue));
}
