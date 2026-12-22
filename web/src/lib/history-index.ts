// Where the current page sits in the tab's history, for browsers without the
// Navigation API: popstate alone can't tell Back from Forward. Every entry
// gets its number in history.state.
const KEY = "__kusoIndex";

type Traversal = (e: PopStateEvent) => number;

const read = (state: unknown): number | undefined => {
  const n = (state as Record<string, unknown> | null | undefined)?.[KEY];
  return typeof n === "number" ? n : undefined;
};

// trackHistoryIndex numbers entries as they are pushed. The function it
// returns must see every popstate and says how far that one went.
export function trackHistoryIndex(history: History): Traversal {
  const push = history.pushState.bind(history);
  const replace = history.replaceState.bind(history);
  let index = read(history.state) ?? 0;
  const stamp = (data: unknown) => ({ ...(data as object | null), [KEY]: index });
  replace(stamp(history.state), "");
  history.pushState = (data, unused, url) => {
    index++;
    push(stamp(data), unused, url);
  };
  history.replaceState = (data, unused, url) => replace(stamp(data), unused, url);
  return (e) => {
    const from = index;
    const to = read(e.state);
    if (to === undefined) {
      // A plain #link makes an entry without going through pushState.
      index++;
      replace(stamp(e.state), "");
    } else {
      index = to;
    }
    return index - from;
  };
}
