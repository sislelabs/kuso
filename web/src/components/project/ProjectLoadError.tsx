import { ErrorState } from "@/components/shared/ErrorState";
import { classifyError } from "@/lib/error-kind";
import { ProjectNotFound } from "./ProjectNotFound";

// ProjectLoadError is the whole page of a service or addon link whose
// project can't be read. It must stay free of project queries: an observer
// that mounts here refetches the failed read, which puts the page back in
// its loading state and unmounts this again, forever.
export function ProjectLoadError({ project, error, onRetry }: { project: string; error: unknown; onRetry: () => void }) {
  if (classifyError(error) === "not-found") return <ProjectNotFound project={project} />;
  return (
    <ErrorState
      what={`the project ${project}`}
      error={error}
      onRetry={onRetry}
      back={{ href: "/projects", label: "All projects" }}
    />
  );
}
