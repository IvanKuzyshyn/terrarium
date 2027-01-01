"use client";

import { useEffect } from "react";

// Retries by itself, so a page left open while the API restarts comes back.
export default function ErrorPage({ retry }: { retry: () => void }) {
  useEffect(() => {
    const t = setInterval(retry, 3000);
    return () => clearInterval(t);
  }, [retry]);
  return (
    <main className="mx-auto flex min-h-screen max-w-sm flex-col justify-center gap-2 px-4">
      <h1 className="text-lg font-semibold text-fg">This page could not be loaded</h1>
      <p className="text-sm text-muted">The Terrarium API may be unreachable. Trying again every few seconds.</p>
    </main>
  );
}
