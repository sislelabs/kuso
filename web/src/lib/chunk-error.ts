// isChunkError: part of the app's own code didn't load. The usual cause is
// an upgrade: the page still asks for the previous version's files.
export function isChunkError(error: unknown): boolean {
  if (!(error instanceof Error)) return false;
  return error.name === "ChunkLoadError" || /failed to load chunk|loading (css )?chunk|dynamically imported module|importing a module script failed/i.test(error.message);
}
