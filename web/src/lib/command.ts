// A command field's text to the argv kuso stores, with the same rules as
// the CLI (cli/cmd/kusoCli/command_parse.go; both run the same vectors):
// nothing is dropped, quotes group, and a line that needs a shell becomes
// `sh -c '<line>'` because the container runs the argv with no shell.

export type ParsedCommand = { kind: "ok"; argv: string[] } | { kind: "error"; error: string };

export function parseCommand(text: string): ParsedCommand {
  const line = text.trim();
  if (!line) return { kind: "error", error: "Command is empty" };
  const split = splitWords(line);
  if (split.kind === "error") return split;
  return { kind: "ok", argv: split.shell ? ["sh", "-c", line] : split.words };
}

// requireCommand throws the parse error, for mutation functions.
export function requireCommand(text: string): string[] {
  const p = parseCommand(text);
  if (p.kind === "error") throw new Error(p.error);
  return p.argv;
}

// formatCommand writes an argv as text parseCommand reads back unchanged.
export function formatCommand(argv: readonly string[]): string {
  return argv.map(quoteWord).join(" ");
}

function quoteWord(w: string): string {
  if (w !== "" && /^[A-Za-z0-9_\-.,:/=@%+#^]+$/.test(w)) return w;
  return `'${w.replace(/'/g, "'\\''")}'`;
}

const ASSIGNMENT = /^[A-Za-z_][A-Za-z0-9_]*=/;
const SHELLS = new Set(["sh", "bash", "ash", "dash", "zsh", "ksh"]);
// Builtins exist only inside a shell: as argv[0] there is no binary to run.
const SHELL_BUILTINS = new Set([
  "exit", "cd", "export", "source", ".", "exec", "set", "unset", "eval", "trap", "ulimit", "umask", "wait", "alias",
  "readonly", "shift", "return",
]);

function isShellName(word: string): boolean {
  return SHELLS.has(word.replace(/\/+$/, "").split("/").pop() ?? "");
}

function expands(next: string | undefined): boolean {
  return next !== undefined && /[A-Za-z0-9{(_?$@*]/.test(next);
}

type Split = { kind: "ok"; words: string[]; shell: boolean } | { kind: "error"; error: string };

function splitWords(line: string): Split {
  const words: string[] = [];
  let shell = false;
  let cur = "";
  let inWord = false;
  let quotedExpansion = false;
  const flush = () => {
    if (!inWord) return;
    words.push(cur);
    cur = "";
    inWord = false;
  };
  for (let i = 0; i < line.length; i++) {
    const c = line[i];
    switch (c) {
      case " ":
      case "\t":
      case "\r":
        flush();
        break;
      case "\n":
      case ";":
      case "&":
      case "|":
      case "<":
      case ">":
        shell = true;
        flush();
        break;
      case "(":
        if (!inWord) shell = true;
        inWord = true;
        cur += c;
        break;
      case "`":
        shell = true;
        inWord = true;
        cur += c;
        break;
      case "$":
        if (expands(line[i + 1])) shell = true;
        inWord = true;
        cur += c;
        break;
      case "\\":
        inWord = true;
        if (i + 1 < line.length) {
          i++;
          cur += line[i];
        }
        break;
      case "'": {
        const end = line.indexOf("'", i + 1);
        if (end < 0) return { kind: "error", error: "Command has an unbalanced single quote" };
        inWord = true;
        cur += line.slice(i + 1, end);
        i = end;
        break;
      }
      case '"': {
        inWord = true;
        let closed = false;
        for (i++; i < line.length; i++) {
          if (line[i] === '"') {
            closed = true;
            break;
          }
          if (line[i] === "\\" && i + 1 < line.length && '"\\$`'.includes(line[i + 1])) i++;
          else if (line[i] === "`" || (line[i] === "$" && expands(line[i + 1]))) quotedExpansion = true;
          cur += line[i];
        }
        if (!closed) return { kind: "error", error: "Command has an unbalanced double quote" };
        break;
      }
      default:
        inWord = true;
        cur += c;
    }
  }
  flush();
  if (words.length > 0) {
    if (ASSIGNMENT.test(words[0]) || SHELL_BUILTINS.has(words[0])) shell = true;
    // Inside a shell's own -c script, $X belongs to that script.
    if (quotedExpansion && !isShellName(words[0])) shell = true;
  }
  return { kind: "ok", words, shell };
}
