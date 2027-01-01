"use client";

import { useRouter } from "next/navigation";
import { useCallback, useEffect } from "react";

// Re-renders the server components if they can be loaded. Without the check, a refresh during an
// outage replaces the page, and a run being watched, with the browser's or Next's error page. An
// outage that begins during the refresh itself still does.
export function useRefresh(): () => Promise<void> {
  const router = useRouter();
  return useCallback(async () => {
    const res = await fetch("/api/health", { cache: "no-store" }).catch(() => null);
    if (res?.ok) router.refresh();
  }, [router]);
}

// Refreshes on an interval while the tab is visible.
export function AutoRefresh({ ms }: { ms: number }) {
  const refresh = useRefresh();
  useEffect(() => {
    const t = setInterval(() => {
      if (document.visibilityState === "visible") void refresh();
    }, ms);
    return () => clearInterval(t);
  }, [refresh, ms]);
  return null;
}
