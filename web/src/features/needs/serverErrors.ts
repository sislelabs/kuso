import type { NeedItem } from "./api";

// The server raises this when an env answers most of its recent requests
// with a 5xx while its pods look healthy.
export const SERVER_ERRORS_KIND = "server-errors";

export function serverErrorsItem(items: readonly NeedItem[] | undefined, service: string, envGroup: string): NeedItem | undefined {
  return items?.find((it) => it.kind === SERVER_ERRORS_KIND && it.service === service && (it.env ?? "production") === envGroup);
}
