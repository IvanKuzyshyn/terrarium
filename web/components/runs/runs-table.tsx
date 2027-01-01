"use client";

import Link from "next/link";
import type { MouseEvent, ReactNode } from "react";
import { Cost } from "@/components/cost";
import { HarnessIcon } from "@/components/harness-icon";
import { LiveDuration, LocalTime } from "@/components/live";
import { RelTime } from "@/components/rel-time";
import { RunStatusDot } from "@/components/status-dot";
import { shortId } from "@/lib/format";
import { isUnsafeRuntime, type Run } from "@/lib/types";

interface Props {
  runs: Run[];
  open: (id: string) => void;
  hrefFor: (id: string) => string;
  activeId: string | null;
}

export function RunsTable({ runs, open, hrefFor, activeId }: Props) {
  if (runs.length === 0) return null;

  // Plain clicks open the drawer in place; modified clicks keep the link's new-tab behaviour.
  const onLink = (e: MouseEvent, id: string) => {
    e.stopPropagation();
    if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
    e.preventDefault();
    open(id);
  };

  return (
    <>
      <div className="hidden overflow-hidden rounded-lg border border-line md:block">
        <table className="w-full border-collapse text-sm">
          <thead className="bg-panel text-left text-[11px] text-muted">
            <tr className="border-b border-line">
              <th scope="col" className="w-36 px-3 py-2 font-medium tracking-widest uppercase">
                When
              </th>
              <th scope="col" className="w-32 px-3 py-2 font-medium tracking-widest uppercase">
                Status
              </th>
              <th scope="col" className="px-3 py-2 font-medium tracking-widest uppercase">
                Run
              </th>
              <th scope="col" className="w-32 px-3 py-2 font-medium tracking-widest uppercase">
                Owner
              </th>
              <th scope="col" className="w-20 px-3 py-2 font-medium tracking-widest uppercase">
                Harness
              </th>
              <th scope="col" className="w-28 px-3 py-2 font-medium tracking-widest uppercase">
                Duration
              </th>
              <th scope="col" className="w-28 px-3 py-2 font-medium tracking-widest uppercase">
                Cost
              </th>
            </tr>
          </thead>
          <tbody>
            {runs.map((r) => (
              <tr
                key={r.id}
                data-run-row={r.id}
                onClick={() => open(r.id)}
                className={`cursor-pointer border-b border-line/70 last:border-0 hover:bg-panel2/70 ${
                  activeId === r.id ? "bg-panel2" : ""
                }`}
              >
                <td className="px-3 py-2.5 align-middle">
                  <LocalTime iso={r.created_at} className="block whitespace-nowrap text-fg" />
                  <span className="text-xs text-muted">
                    <RelTime iso={r.created_at} />
                  </span>
                </td>
                <td className="px-3 py-2.5 align-middle">
                  <RunStatusDot run={r} />
                  <UnsafeRuntime run={r} />
                </td>
                <td className="max-w-0 px-3 py-2.5 align-middle">
                  <RunName r={r} href={hrefFor(r.id)} onClick={(e) => onLink(e, r.id)} />
                </td>
                <td className="max-w-0 truncate px-3 py-2.5 align-middle font-mono text-xs text-muted" title={r.owner}>
                  {r.owner}
                </td>
                <td className="px-3 py-2.5 align-middle">
                  <HarnessIcon harness={r.harness} />
                </td>
                <td className="px-3 py-2.5 align-middle text-fg">
                  <LiveDuration run={r} />
                </td>
                <td className="px-3 py-2.5 align-middle">
                  <Cost run={r} />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>

      <ul className="flex flex-col gap-2 md:hidden">
        {runs.map((r) => (
          <li
            key={r.id}
            data-run-row={r.id}
            onClick={() => open(r.id)}
            className={`flex cursor-pointer flex-col gap-2 rounded-lg border border-line p-3 ${activeId === r.id ? "bg-panel2" : "bg-panel"}`}
          >
            <div className="flex items-start justify-between gap-3">
              <div className="min-w-0 flex-1">
                <RunName r={r} href={hrefFor(r.id)} onClick={(e) => onLink(e, r.id)} />
              </div>
              <HarnessIcon harness={r.harness} size={24} />
            </div>
            <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs">
              <RunStatusDot run={r} />
              <UnsafeRuntime run={r} />
              <Meta>
                <LocalTime iso={r.created_at} /> · <RelTime iso={r.created_at} />
              </Meta>
              <Meta>
                <LiveDuration run={r} />
              </Meta>
              <Meta>{r.owner}</Meta>
            </div>
            <Cost run={r} />
          </li>
        ))}
      </ul>
    </>
  );
}

function RunName({ r, href, onClick }: { r: Run; href: string; onClick: (e: MouseEvent) => void }) {
  return (
    <div className="min-w-0">
      <Link href={href} scroll={false} onClick={onClick} className="block truncate font-medium text-fg hover:underline" title={r.name}>
        {r.name}
      </Link>
      <div className="truncate font-mono text-xs text-muted">
        {shortId(r.id)}
        {r.repo && <> · {r.repo}</>}
        {r.follow_up && <> · follow-up of {shortId(r.follow_up.of)}</>}
      </div>
      {r.error && (
        <div className="truncate text-xs text-red-300/90" title={r.error}>
          {r.error}
        </div>
      )}
    </div>
  );
}

function UnsafeRuntime({ run }: { run: Run }) {
  if (!isUnsafeRuntime(run)) return null;
  return (
    <span
      title={`The sandbox was a plain container (${run.runtime}), not gVisor.`}
      className="block w-max rounded border border-amber-500/40 bg-amber-500/10 px-1.5 text-[11px] leading-4 whitespace-nowrap text-amber-200"
    >
      Unsafe runtime
    </span>
  );
}

function Meta({ children }: { children: ReactNode }) {
  return <span className="text-muted">{children}</span>;
}
