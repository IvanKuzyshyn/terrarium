"use client";

import Link from "next/link";
import { useEffect, useId, useRef, useState } from "react";
import { StatusDot } from "@/components/status-dot";
import type { RunsQuery } from "@/lib/query";
import { STATUSES } from "@/lib/types";

export function Toolbar({
  query,
  update,
  pending,
}: {
  query: RunsQuery;
  update: (patch: Partial<RunsQuery>) => void;
  pending: boolean;
}) {
  return (
    <div className="flex flex-wrap items-center gap-2">
      <MultiSelect
        label="Status"
        options={STATUSES}
        selected={query.status}
        render={(v) => <StatusDot status={v} />}
        onChange={(status) => update({ status })}
      />
      <div className="ml-auto flex items-center gap-2">
        <span aria-live="polite" className="w-4 text-muted">
          {pending && <span className="block h-3 w-3 animate-spin rounded-full border border-muted border-t-transparent" aria-label="Loading" />}
        </span>
        <Link href="/new" className="flex h-9 items-center rounded-md bg-accent px-3 text-sm font-medium text-black">
          Start a run
        </Link>
      </div>
    </div>
  );
}

function MultiSelect<T extends string>({
  label,
  options,
  selected,
  render,
  onChange,
}: {
  label: string;
  options: readonly T[];
  selected: T[];
  render: (v: T) => React.ReactNode;
  onChange: (v: T[]) => void;
}) {
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLDivElement>(null);
  const id = useId();
  useEffect(() => {
    if (!open) return;
    const onDown = (e: MouseEvent) => {
      if (!ref.current?.contains(e.target as Node)) setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOpen(false);
    };
    document.addEventListener("mousedown", onDown);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDown);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);
  const toggle = (v: T) =>
    onChange(options.filter((o) => (o === v ? !selected.includes(o) : selected.includes(o))));
  return (
    <div ref={ref} className="relative">
      <button
        type="button"
        aria-expanded={open}
        aria-controls={id}
        onClick={() => setOpen((o) => !o)}
        className={`flex h-9 items-center gap-1.5 rounded-md border px-2.5 text-sm hover:bg-panel2 ${
          selected.length ? "border-accent/60 bg-accent/10 text-fg" : "border-line bg-panel text-fg"
        }`}
      >
        {label}
        {selected.length > 0 && <span className="rounded bg-accent/20 px-1 font-mono text-xs text-accent">{selected.length}</span>}
        <svg viewBox="0 0 16 16" width="12" height="12" fill="none" stroke="currentColor" strokeWidth="1.5" className="text-muted" aria-hidden>
          <path d="m4 6 4 4 4-4" strokeLinecap="round" strokeLinejoin="round" />
        </svg>
      </button>
      {open && (
        <div
          id={id}
          role="group"
          aria-label={`${label} filter`}
          className="absolute left-0 z-30 mt-1 min-w-48 rounded-md border border-line bg-panel p-1 shadow-xl shadow-black/40"
        >
          {options.map((o) => (
            <label key={o} className="flex cursor-pointer items-center gap-2 rounded px-2 py-1.5 text-sm hover:bg-panel2">
              <input type="checkbox" checked={selected.includes(o)} onChange={() => toggle(o)} className="accent-sky-500" value={o} />
              {render(o)}
            </label>
          ))}
          {selected.length > 0 && (
            <button
              type="button"
              onClick={() => onChange([])}
              className="mt-1 w-full rounded border-t border-line px-2 py-1.5 text-left text-xs text-muted hover:text-fg"
            >
              Clear
            </button>
          )}
        </div>
      )}
    </div>
  );
}
