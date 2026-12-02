// plainReason turns a Kubernetes container/pod reason into a sentence a
// person can act on. The raw term stays available to the caller for the
// "Infrastructure details" view; unknown reasons return null so the
// caller can fall back to its own copy.
export interface PlainReason {
  sentence: string;
  // What to do about it, when there's one obvious thing.
  action?: string;
}

const REASONS: Record<string, PlainReason> = {
  CrashLoopBackOff: {
    sentence: "Crashes on start and keeps restarting.",
    action: "The last lines it printed before exiting usually say why.",
  },
  Error: { sentence: "Exited with an error.", action: "Check the logs for the last lines before it stopped." },
  OOMKilled: {
    sentence: "Ran out of memory and was stopped.",
    action: "Pick a bigger size in Settings, or look for a memory leak.",
  },
  ImagePullBackOff: {
    sentence: "Can't download the app's image.",
    action: "Check the image name and tag, and the registry login if it's private.",
  },
  ErrImagePull: {
    sentence: "Can't download the app's image.",
    action: "Check the image name and tag, and the registry login if it's private.",
  },
  InvalidImageName: { sentence: "The image name isn't valid.", action: "Fix the image reference in Settings." },
  CreateContainerConfigError: {
    sentence: "Can't start: a variable it needs points at a secret that doesn't exist.",
    action: "Check the Variables tab for a missing value.",
  },
  CreateContainerError: { sentence: "Couldn't be started.", action: "Check the start command in Settings." },
  ContainerCreating: { sentence: "Starting up." },
  PodInitializing: { sentence: "Starting up." },
  Pending: { sentence: "Waiting for room on a server to start." },
  Unschedulable: {
    sentence: "No server has room for it.",
    action: "Pick a smaller size, or ask an admin to add capacity.",
  },
  FailedScheduling: {
    sentence: "No server has room for it.",
    action: "Pick a smaller size, or ask an admin to add capacity.",
  },
  Evicted: { sentence: "Was moved off its server, which ran low on resources." },
  Completed: { sentence: "Finished and exited." },
  Terminating: { sentence: "Shutting down." },
  DeadlineExceeded: { sentence: "Took too long and was stopped." },
  BackOff: { sentence: "Keeps failing and is waiting before the next try." },
};

export function plainReason(raw: string | undefined | null): PlainReason | null {
  if (!raw) return null;
  return REASONS[raw.trim()] ?? null;
}
