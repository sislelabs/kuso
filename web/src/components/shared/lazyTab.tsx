"use client";

import { Component, useState, type ComponentType, type ReactNode } from "react";
import dynamic from "next/dynamic";
import { RefreshCw, RotateCw } from "lucide-react";
import { Button } from "@/components/ui/button";
import { EmptyState } from "@/components/shared/EmptyState";
import { LoadingState } from "@/components/ui/loading-state";
import { isChunkError } from "@/lib/chunk-error";

class ChunkBoundary extends Component<{ children: ReactNode; onRetry: () => void }, { error: unknown }> {
  state: { error: unknown } = { error: null };

  static getDerivedStateFromError(error: unknown) {
    return { error };
  }

  render() {
    const { error } = this.state;
    if (!error) return this.props.children;
    if (!isChunkError(error)) throw error;
    return (
      <div role="alert" className="m-5">
        <EmptyState
          icon={<RefreshCw className="h-5 w-5" />}
          title="This tab couldn't load"
          description="Either the connection dropped, or kuso was updated since you opened this page and needs a reload."
          action={
            <div className="flex flex-wrap justify-center gap-2">
              <Button size="sm" onClick={() => window.location.reload()}>
                <RotateCw className="h-3.5 w-3.5" />
                Reload page
              </Button>
              <Button size="sm" variant="secondary" onClick={this.props.onRetry}>
                Try again
              </Button>
            </div>
          }
        />
      </div>
    );
  }
}

const loading = () => <LoadingState kind="card" className="m-5" />;

// lazyTab loads a tab's code when it's first shown. A failed load stays in
// the tab, and trying again asks for the file again: React.lazy remembers a
// failure for good, so each try needs a new component.
export function lazyTab<P extends object>(load: () => Promise<ComponentType<P>>): ComponentType<P> {
  const make = () => dynamic<P>(load, { ssr: false, loading });
  let current = make();
  return function LazyTab(props: P) {
    const [{ Tab, tries }, setTab] = useState(() => ({ Tab: current, tries: 0 }));
    return (
      <ChunkBoundary
        key={tries}
        onRetry={() => {
          current = make();
          setTab({ Tab: current, tries: tries + 1 });
        }}
      >
        <Tab {...props} />
      </ChunkBoundary>
    );
  };
}
