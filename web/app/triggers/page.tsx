import Link from "next/link";
import type { ReactNode } from "react";
import { AutoRefresh } from "@/components/auto-refresh";
import { LocalTime } from "@/components/live";
import { RelTime } from "@/components/rel-time";
import { StatusDot } from "@/components/status-dot";
import { TopNav } from "@/components/top-nav";
import { listDeliveries } from "@/lib/api";
import { requireAuth } from "@/lib/auth";
import { shortId } from "@/lib/format";
import { PAGE_SIZE, parseQuery } from "@/lib/query";
import type { Delivery } from "@/lib/types";

export default async function TriggersPage({ searchParams }: PageProps<"/triggers">) {
  const { name } = await requireAuth();
  const { page } = parseQuery(await searchParams);
  const offset = (page - 1) * PAGE_SIZE;
  const { deliveries, total } = await listDeliveries(PAGE_SIZE, offset);

  return (
    <div className="min-h-screen">
      <TopNav user={name} />
      <main className="mx-auto flex max-w-[1600px] flex-col gap-4 px-3 py-5 sm:px-6">
        <div>
          <h1 className="text-xl font-semibold text-fg">Trigger deliveries</h1>
          <p className="text-sm text-muted">
            What became of each event that a trigger received, newest first. The last 1000 of each trigger are kept. Requests with wrong
            credentials are not listed.
          </p>
        </div>
        <AutoRefresh ms={3000} />
        {deliveries.length === 0 ? (
          <p className="rounded-lg border border-line bg-panel px-4 py-10 text-center text-sm text-muted">
            {total > 0 ? "No deliveries on this page." : "No deliveries yet."}
          </p>
        ) : (
          <ul className="overflow-hidden rounded-lg border border-line text-sm">
            {deliveries.map((d) => (
              <Row key={d.id} d={d} />
            ))}
          </ul>
        )}
        <nav aria-label="Pagination" className="flex items-center justify-between gap-3 text-sm text-muted">
          <span className="tabular-nums">
            {deliveries.length === 0 ? "0–0" : `${offset + 1}–${offset + deliveries.length}`} of {total}
          </span>
          <div className="flex gap-2">
            {page > 1 && <PageLink page={page - 1}>Previous</PageLink>}
            {offset + deliveries.length < total && <PageLink page={page + 1}>Next</PageLink>}
          </div>
        </nav>
      </main>
    </div>
  );
}

function Row({ d }: { d: Delivery }) {
  return (
    <li className="grid gap-x-4 gap-y-1 border-b border-line/70 px-3 py-2.5 last:border-0 md:grid-cols-[9rem_7rem_12rem_1fr]">
      <div>
        <LocalTime iso={d.created_at} className="whitespace-nowrap text-fg" />
        <span className="ml-2 text-xs text-muted md:ml-0 md:block">
          <RelTime iso={d.created_at} />
        </span>
      </div>
      <StatusDot status={d.outcome} className="self-start" />
      <span className="min-w-0 font-mono text-xs leading-5 break-words text-fg">{d.trigger}</span>
      <div className="min-w-0 break-words">
        {d.run_id && (
          <Link href={`/?run=${d.run_id}`} className="text-accent hover:underline">
            Run {shortId(d.run_id)}
          </Link>
        )}
        {d.reason && <p className="text-fg">{d.reason}</p>}
        {d.event_id && <p className="font-mono text-xs break-all text-muted">event {d.event_id}</p>}
      </div>
    </li>
  );
}

function PageLink({ page, children }: { page: number; children: ReactNode }) {
  return (
    <Link href={`/triggers?page=${page}`} className="rounded-md border border-line px-3 py-1 hover:bg-panel2">
      {children}
    </Link>
  );
}
