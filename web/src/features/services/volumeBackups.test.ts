import { describe, expect, it } from "vitest";
import { copyNote, isFinalPhase, restoreIntoError, volumeBadge, volumeBackupDownloadURL } from "./volumeBackups";

describe("volumeBadge", () => {
  it("is only green when a scheduled backup has landed", () => {
    expect(volumeBadge({ scheduled: false, healthy: false, unprotected: true }).tone).toBe("warning");
    expect(volumeBadge({ scheduled: true, healthy: false, unprotected: false }).tone).toBe("danger");
    expect(volumeBadge({ scheduled: true, healthy: false, unprotected: true, pending: true }).label).toBe("Being set up");
    expect(volumeBadge({ scheduled: true, healthy: true, unprotected: true }).tone).toBe("neutral");
    expect(volumeBadge({ scheduled: true, healthy: true, unprotected: false }).tone).toBe("success");
  });
});

describe("stored copies", () => {
  it("warns about a copy that changed while it was taken", () => {
    expect(copyNote({ consistency: "changed" })).toMatch(/changed/);
    expect(copyNote({ consistency: "stable" })).toBeNull();
    expect(copyNote({ consistency: "stable", stopped: true })).toBe("service stopped");
  });
  it("keeps polling until the job ends", () => {
    expect(isFinalPhase("Stopping")).toBe(false);
    expect(isFinalPhase(undefined)).toBe(false);
    expect(isFinalPhase("Failed")).toBe(true);
  });
  it("escapes the key in the download link", () => {
    const url = volumeBackupDownloadURL({ project: "p", service: "s", volume: "data", env: "production" }, "p/.volumes/e/data/x.tar.gz");
    expect(url).toContain("key=p%2F.volumes%2Fe%2Fdata%2Fx.tar.gz");
  });
});

describe("restoreIntoError", () => {
  it("refuses names in use and names kuso can't make", () => {
    expect(restoreIntoError("data", ["data"])).toMatch(/exists/);
    expect(restoreIntoError("Data!", [])).toMatch(/Lowercase/);
    expect(restoreIntoError("data-restored", ["data"])).toBeNull();
  });
});
