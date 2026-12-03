// The server's test (handlers/change_requests.go secretIn): a whole
// ${{ reference }} names its source; anything else is a value, and a
// change request never stores one.
const WHOLE_REF = /^\$\{\{\s*[A-Za-z0-9_.-]+\s*\}\}$/;

export const VALUE_NOT_REQUESTABLE =
  "A variable's value can't be sent as a change request, because requests never store secrets. Enter a reference such as ${{ addon.KEY }}, or ask a project admin to set it.";

export function unrequestableValue(value: string): string | null {
  return value === "" || WHOLE_REF.test(value) ? null : VALUE_NOT_REQUESTABLE;
}
