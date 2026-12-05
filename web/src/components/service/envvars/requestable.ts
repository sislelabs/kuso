// A change request may carry a variable's value when the server would store
// it as plain (handlers/change_requests.go plainVarValue, the same rule that
// masks env values). The server decides; its refusal names the field.
export const REQUEST_VALUE_NOTE =
  "A plain value can be requested. A secret (a key, password or URL with credentials) can't: enter a reference such as ${{ addon.KEY }}, or ask a project admin to set it.";

export function envOnlyDescription({
  env,
  ownService,
  requesting,
}: {
  env: string;
  ownService: boolean;
  requesting: boolean;
}): string {
  if (requesting) {
    return `Asks a project admin to set this for ${env}. Nothing changes until one approves it; then ${env} restarts.`;
  }
  const scope = ownService ? "" : `Wins over the shared value in ${env}. Other environments keep theirs. `;
  return `${scope}It applies now and restarts ${env} only.`;
}
