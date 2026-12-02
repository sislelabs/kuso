"use client";

import { useEffect, useState } from "react";

// Mirrors defaultHost in server-go/internal/projects/services_ops.go.
// Keep the two in step: the server decides the real host, this only
// predicts it for previews in the UI.
export function defaultServiceHost(
  service: string,
  project: string,
  projectBaseDomain: string,
  instanceDomain: string
): string {
  const base = trimDots(projectBaseDomain);
  if (base === "") {
    const inst = trimDots(instanceDomain);
    if (service === project) return `${project}.${inst}`;
    return `${service}.${project}.${inst}`;
  }
  if (service === project) return base;
  return `${service}.${base}`;
}

// Mirrors buildEnvHost in server-go/internal/projects/env_groups.go: the
// host a service gets in a whole-project environment such as staging.
export function envGroupServiceHost(
  service: string,
  project: string,
  env: string,
  projectBaseDomain: string,
  instanceDomain: string
): string {
  const base = trimDots(projectBaseDomain) || trimDots(instanceDomain);
  if (service === project) return `${env}-${project}.${base}`;
  if (base.startsWith(`${project}.`)) return `${service}-${env}.${base}`;
  return `${service}-${env}.${project}.${base}`;
}

function trimDots(s: string): string {
  return s.trim().replace(/^\.+|\.+$/g, "");
}

// The server's fallback base is KUSO_DOMAIN, which the installer also
// uses as the UI's hostname, so the page's own host is the best guess
// the browser has. Empty until mounted (static export pre-render).
export function useInstanceDomain(): string {
  const [host, setHost] = useState("");
  useEffect(() => {
    setHost(window.location.hostname);
  }, []);
  return host;
}
