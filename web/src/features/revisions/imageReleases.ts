import type { Revision } from "./api";

export interface ImageRelease {
  revision: Revision;
  repository: string;
  tag: string;
  ref: string;
  // The release the service runs now: the newest one whose ref matches
  // the service's image.
  current: boolean;
  // Why the image changed: a rollback/revert from History, the image the
  // service was created with, or a tag someone set by hand.
  source: "rollback" | "create" | "promotion" | "edit";
  // The environment a promotion came from.
  from?: string;
  // Older releases folded into this row: a back-and-forth between the
  // same two tags collapses into its newest step.
  folded?: ImageRelease[];
}

function promotedFrom(rev: Revision): string | undefined {
  const s = rev.snapshot;
  if (!s || typeof s !== "object") return undefined;
  const { op, from } = s as Record<string, unknown>;
  return op === "environment.image" && typeof from === "string" && from ? from : undefined;
}

function sourceOf(rev: Revision): ImageRelease["source"] {
  const s = rev.snapshot;
  if (s && typeof s === "object" && typeof (s as Record<string, unknown>).revertOf === "string") return "rollback";
  if (rev.summary === "create") return "create";
  if (promotedFrom(rev)) return "promotion";
  return "edit";
}

function patchImage(snapshot: unknown): { repository: string; tag: string } | null {
  if (!snapshot || typeof snapshot !== "object") return null;
  const o = snapshot as Record<string, unknown>;
  // An env-scoped rollback records {op:"environment.image", image}.
  if (o.op === "environment.image") return imageOf(o.image);
  const patch = o.patch;
  if (!patch || typeof patch !== "object") return null;
  return imageOf((patch as Record<string, unknown>).image);
}

function imageOf(image: unknown): { repository: string; tag: string } | null {
  if (!image || typeof image !== "object") return null;
  const { repository, tag } = image as Record<string, unknown>;
  if (typeof repository !== "string" || !repository.trim()) return null;
  return { repository: repository.trim(), tag: typeof tag === "string" && tag.trim() ? tag.trim() : "latest" };
}

export const LIVE_IMAGES_ANNOTATION = "kuso.sislelabs.com/live-images";

// liveImagesOf reads the env's record of images that fully rolled out
// (written by newer servers). null = no record, so nothing is "never ran".
export function liveImagesOf(annotations: Record<string, string> | undefined): { since: number; refs: Set<string> } | null {
  const raw = annotations?.[LIVE_IMAGES_ANNOTATION];
  if (!raw) return null;
  try {
    const v: unknown = JSON.parse(raw);
    if (!v || typeof v !== "object") return null;
    const { since, refs } = v as Record<string, unknown>;
    const t = typeof since === "string" ? Date.parse(since) : NaN;
    if (!Number.isFinite(t) || !Array.isArray(refs)) return null;
    return { since: t, refs: new Set(refs.filter((r): r is string => typeof r === "string")) };
  } catch {
    return null;
  }
}

// neverRan: a release saved after the env started recording that never
// reached a fully ready rollout there (a tag that never pulled, a crash on
// start). Releases from before the record began are unknown, not failed.
export function neverRan(release: ImageRelease, live: { since: number; refs: Set<string> } | null): boolean {
  if (!live || release.current) return false;
  return Date.parse(release.revision.createdAt) >= live.since && !live.refs.has(release.ref);
}

export function imageRef(repository: string, tag: string | undefined): string {
  return `${repository}:${tag || "latest"}`;
}

// A deploy to the service's primary environment records the env's image
// change and an informational copy on the service. Shown together (the
// panel reads both histories) that one deploy read as two releases.
function dropMirroredEnvImages(revisions: Revision[]): Revision[] {
  const key = (r: Revision): string | null => {
    const s = r.snapshot;
    if (!s || typeof s !== "object") return null;
    const o = s as Record<string, unknown>;
    const img = o.op === "environment.image" ? imageOf(o.image) : null;
    return img ? `${String(o.service)}/${String(o.env)}/${imageRef(img.repository, img.tag)}` : null;
  };
  const informational = (r: Revision): boolean =>
    !!r.snapshot && typeof r.snapshot === "object" && (r.snapshot as Record<string, unknown>).informational === true;
  const owned = new Map<string, number[]>();
  for (const r of revisions) {
    const k = key(r);
    if (k && !informational(r)) owned.set(k, [...(owned.get(k) ?? []), Date.parse(r.createdAt)]);
  }
  return revisions.filter((r) => {
    const k = key(r);
    if (!k || !informational(r) || r.kind !== "service") return true;
    const t = Date.parse(r.createdAt);
    return !(owned.get(k) ?? []).some((o) => Math.abs(o - t) < 60_000);
  });
}

export const OWN_IMAGE_ANNOTATION = "kuso.sislelabs.com/own-image";

// releaseRevisionsFor picks the revisions an environment's release list
// reads. The service's history is production's: it records production's
// deploys and promotions, and its image edits reach another environment
// only while that one follows the service (no own-image mark). Read as a
// named environment's, those rows came out Live or Replaced for an
// environment they never touched.
export function releaseRevisionsFor(
  serviceRevs: Revision[],
  envRevs: Revision[],
  env: { primary: boolean; ownImage: boolean },
): Revision[] {
  if (env.primary) return [...serviceRevs, ...envRevs];
  const shared = serviceRevs.filter((r) => {
    const s = r.snapshot;
    if (s && typeof s === "object" && (s as Record<string, unknown>).op === "environment.image") return false;
    return !env.ownImage || !patchImage(s);
  });
  return [...shared, ...envRevs];
}

// imageReleases picks the revisions that set a runtime=image service's
// image (each saved tag, plus the create-time one on newer servers),
// newest first. Everything else stays a plain config change.
export function imageReleases(
  revisions: Revision[],
  currentImage: { repository?: string; tag?: string } | undefined,
): { releases: ImageRelease[]; other: Revision[] } {
  const currentRef = currentImage?.repository ? imageRef(currentImage.repository, currentImage.tag) : "";
  const sorted = dropMirroredEnvImages(revisions).sort((a, b) => Date.parse(b.createdAt) - Date.parse(a.createdAt));
  const releases: ImageRelease[] = [];
  const other: Revision[] = [];
  let currentFound = false;
  for (const revision of sorted) {
    const img = patchImage(revision.snapshot);
    if (!img) {
      other.push(revision);
      continue;
    }
    const ref = imageRef(img.repository, img.tag);
    const current = !currentFound && ref === currentRef;
    if (current) currentFound = true;
    releases.push({ revision, repository: img.repository, tag: img.tag, ref, current, source: sourceOf(revision), from: promotedFrom(revision) });
  }
  return { releases, other };
}

// collapseFlipFlops folds a run of 3+ consecutive releases that only
// alternate between two refs (1.28 → 1.27 → 1.28 → …) into its newest
// row, so a few quick rollbacks don't bury the history. Input and output
// are newest first; a folded run keeps the current release on top.
// `keep` marks releases that must stay their own row (a failed release);
// a run never reaches across one.
export function collapseFlipFlops(releases: ImageRelease[], keep: (r: ImageRelease) => boolean = () => false): ImageRelease[] {
  const out: ImageRelease[] = [];
  let i = 0;
  while (i < releases.length) {
    const head = releases[i];
    let j = i + 1;
    if (!keep(head) && j < releases.length && releases[j].ref !== head.ref && !keep(releases[j])) {
      const other = releases[j].ref;
      j++;
      while (j < releases.length && !keep(releases[j]) && releases[j].ref === (((j - i) % 2 === 0) ? head.ref : other)) j++;
    }
    const run = releases.slice(i, j);
    if (run.length >= 3) {
      out.push({ ...head, folded: run.slice(1) });
      i = j;
    } else {
      out.push(head);
      i++;
    }
  }
  return out;
}

// shortDigest turns a kubelet imageID ("ghcr.io/x/app@sha256:abc…") into
// "sha256:abc1234567ab"; "" when there's no digest in it.
export function shortDigest(imageID: string | undefined): string {
  const m = /sha256:([0-9a-f]{12})/.exec(imageID ?? "");
  return m ? `sha256:${m[1]}` : "";
}
