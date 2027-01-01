"use client";

import { useEffect, useState, useSyncExternalStore } from "react";
import { absTime, formatDuration } from "@/lib/format";
import { hasEnded, type Run } from "@/lib/types";

const noopSubscribe = () => () => {};

// False during SSR and hydration, true afterwards: lets time-zone dependent text re-render on the
// client instead of keeping the server's (UTC) rendering.
function useHydrated(): boolean {
  return useSyncExternalStore(
    noopSubscribe,
    () => true,
    () => false,
  );
}

// Current time, updated every `ms`; null until the first tick so server and client agree.
function useNow(ms: number, enabled = true): number | null {
  const [now, setNow] = useState<number | null>(null);
  useEffect(() => {
    if (!enabled) return;
    const t = setInterval(() => setNow(Date.now()), ms);
    return () => clearInterval(t);
  }, [ms, enabled]);
  return enabled ? now : null;
}

export function LocalTime({ iso, className }: { iso: string; className?: string }) {
  const hydrated = useHydrated();
  return (
    <time dateTime={iso} title={iso} className={className}>
      {hydrated ? absTime(iso) : iso.slice(0, 16).replace("T", " ")}
    </time>
  );
}

// How long the run has been or was running; ticks every second until it ends.
export function LiveDuration({ run }: { run: Run }) {
  const now = useNow(1000, run.started_at !== undefined && !hasEnded(run.status));
  const end = run.ended_at ? Date.parse(run.ended_at) : now;
  if (!run.started_at || end === null) return <span>–</span>;
  return <span className="tabular-nums">{formatDuration((end - Date.parse(run.started_at)) / 1000)}</span>;
}
