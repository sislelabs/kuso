import { requireCommand } from "@/lib/command";

export type ReleasePatch =
  | { command: string[]; timeoutSeconds: number; rehearse?: boolean }
  | { clear: true }
  | { rehearse: boolean };

// Body for the `release` field of a service PATCH, or undefined when the
// hook is unchanged. An untouched command re-sends `originalArgv` verbatim.
// Throws when the edited command doesn't parse.
export function releasePatch(
  command: string,
  timeout: string,
  baseCommand: string,
  baseTimeout: string,
  originalArgv: string[] | undefined,
): ReleasePatch | undefined {
  if (command === baseCommand && timeout === baseTimeout) return undefined;
  const argv =
    command === baseCommand && originalArgv && originalArgv.length > 0
      ? originalArgv
      : command.trim()
        ? requireCommand(command)
        : [];
  if (argv.length > 0) return { command: argv, timeoutSeconds: Number(timeout) || 0 };
  if (baseCommand.trim().length > 0) return { clear: true };
  return undefined;
}

// withRehearse adds a changed rehearse switch to the release patch. The
// server keeps the switch across command edits and refuses it without a
// hook, so it goes alone when only it changed and never with a clear.
export function withRehearse(
  patch: ReleasePatch | undefined,
  rehearse: boolean,
  baseRehearse: boolean,
): ReleasePatch | undefined {
  if (rehearse === baseRehearse || (patch && "clear" in patch)) return patch;
  if (patch && "command" in patch) return { ...patch, rehearse };
  return { rehearse };
}
