// copyText writes to the clipboard, falling back to execCommand when the
// async API is missing or rejects (non-secure origins, some iframes).
export async function copyText(text: string): Promise<boolean> {
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text);
      return true;
    }
  } catch {
    // fall through to the legacy path
  }
  try {
    const ta = document.createElement("textarea");
    ta.value = text;
    ta.setAttribute("readonly", "");
    ta.style.position = "fixed";
    ta.style.opacity = "0";
    document.body.appendChild(ta);
    ta.select();
    const ok = document.execCommand("copy");
    document.body.removeChild(ta);
    return ok;
  } catch {
    return false;
  }
}

// copyTextOrThrow is copyText for callers that handle failure in a catch.
export async function copyTextOrThrow(text: string): Promise<void> {
  if (!(await copyText(text))) throw new Error("Clipboard unavailable");
}
