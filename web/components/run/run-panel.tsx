"use client";

import { useActionState, useEffect, useMemo, useRef, useState, type ReactNode, type RefObject } from "react";
import { cancelRun } from "@/app/actions";
import { useRefresh } from "@/components/auto-refresh";
import { costLabel, costTitle } from "@/components/cost";
import { HARNESS_LABELS, HarnessIcon } from "@/components/harness-icon";
import { LiveDuration, LocalTime } from "@/components/live";
import { RelTime } from "@/components/rel-time";
import { RunStatusDot } from "@/components/status-dot";
import { githubWork, harnessEvent, lastMessage, repeatedResults } from "@/lib/events";
import { formatBytes, formatTokens, shortId } from "@/lib/format";
import { hasEnded, isCancelling, isUnsafeRuntime, type EgressPayload, type EventKind, type Network, type Run, type RunEvent, type RunStatus } from "@/lib/types";
import { EventItem, egressReason } from "./event-item";
import { CloseButton } from "./close-button";
import { FollowUpForm, inheritedText, Lineage, RunLink, RunLinks } from "./follow-up";

const KINDS: EventKind[] = ["lifecycle", "harness", "stderr", "egress", "system"];
type Conn = "connecting" | "live" | "reconnecting" | "ended";
type Tab = "timeline" | "result" | "network" | "details";

function useEventStream(runId: string) {
  const refresh = useRefresh();
  const [events, setEvents] = useState<RunEvent[]>([]);
  const [conn, setConn] = useState<Conn>("connecting");

  useEffect(() => {
    let es: EventSource | null = null;
    let lastId = 0;
    let ended = false;
    let batch: RunEvent[] = [];
    let flush: ReturnType<typeof setTimeout> | undefined;
    let retry: ReturnType<typeof setTimeout> | undefined;

    const onEvent = (m: MessageEvent<string>) => {
      const ev = JSON.parse(m.data) as RunEvent;
      // Ids only grow within a run, so anything else is a repeat.
      if (ev.id <= lastId) return;
      lastId = ev.id;
      batch.push(ev);
      if (ev.kind === "lifecycle" && hasEnded(ev.payload.status as RunStatus)) ended = true;
      // A finished run sends its whole history at once; rendering it event by event is slow.
      flush ??= setTimeout(() => {
        const added = batch;
        batch = [];
        flush = undefined;
        setEvents((prev) => [...prev, ...added]);
        if (added.some((e) => e.kind === "lifecycle")) void refresh();
      }, 100);
    };

    const connect = () => {
      // Native EventSource resends Last-Event-ID on its own retries; `after` covers manual reconnects.
      es = new EventSource(`/api/runs/${encodeURIComponent(runId)}/events?after=${lastId}`);
      es.onopen = () => setConn("live");
      for (const k of KINDS) es.addEventListener(k, onEvent as EventListener);
      es.onerror = () => {
        // The API closes the stream after the last event, which looks like a dropped connection. Only
        // the event that ended the run tells them apart; the run's status would hide missing events.
        if (ended) {
          es?.close();
          setConn("ended");
          return;
        }
        setConn("reconnecting");
        if (es?.readyState === EventSource.CLOSED) retry = setTimeout(connect, 3000);
      };
    };
    connect();

    return () => {
      es?.close();
      clearTimeout(flush);
      clearTimeout(retry);
    };
  }, [runId, refresh]);

  return { events, conn };
}

export function RunPanel({ run, onClose }: { run: Run; onClose: () => void }) {
  const { events, conn } = useEventStream(run.id);
  const [tab, setTab] = useState<Tab>(hasEnded(run.status) ? "result" : "timeline");
  const scrollRef = useRef<HTMLDivElement>(null);
  const egress = useMemo(() => events.filter((e) => e.kind === "egress"), [events]);
  const blocked = egress.filter((e) => e.payload.decision === "denied").length;

  useFollowTail(scrollRef, tab === "timeline" ? events.length : 0);

  const tabs: { id: Tab; label: string; badge?: ReactNode }[] = [
    { id: "timeline", label: "Timeline", badge: <Count n={events.length} /> },
    { id: "result", label: "Result" },
    { id: "network", label: "Network", badge: <Count n={blocked} alert={blocked > 0} label="blocked" /> },
    { id: "details", label: "Details" },
  ];

  return (
    <div className="flex h-full flex-col">
      <Header run={run} onClose={onClose} />

      <div role="tablist" aria-label="Run views" className="flex shrink-0 gap-1 overflow-x-auto border-b border-line px-3 sm:px-5">
        {tabs.map((t) => (
          <button
            key={t.id}
            type="button"
            role="tab"
            id={`tab-${t.id}`}
            aria-selected={tab === t.id}
            aria-controls={`panel-${t.id}`}
            onClick={() => setTab(t.id)}
            className={`-mb-px flex items-center gap-1.5 border-b-2 px-1.5 py-2.5 sm:px-2.5 text-sm whitespace-nowrap ${
              tab === t.id ? "border-accent text-fg" : "border-transparent text-muted hover:text-fg"
            }`}
          >
            {t.label}
            {t.badge}
          </button>
        ))}
        <span className="ml-auto self-center pl-3 font-mono text-[11px] whitespace-nowrap text-muted">
          <span className="sr-only sm:not-sr-only">stream </span>
          <ConnDot conn={conn} />
        </span>
      </div>

      <div
        ref={scrollRef}
        role="tabpanel"
        id={`panel-${tab}`}
        aria-labelledby={`tab-${tab}`}
        className="min-h-0 flex-1 overflow-y-auto overscroll-contain px-3 py-3 sm:px-5"
      >
        {tab === "timeline" && <Timeline run={run} events={events} />}
        {tab === "result" && <Result run={run} events={events} complete={conn === "ended"} />}
        {tab === "network" && <NetworkPanel run={run} egress={egress} />}
        {tab === "details" && <Details run={run} />}
      </div>
      <FollowUpForm run={run} />
    </div>
  );
}

function Count({ n, alert, label }: { n: number; alert?: boolean; label?: string }) {
  return (
    <span
      aria-label={label ? `${n} ${label}` : undefined}
      className={`rounded px-1.5 font-mono text-[11px] ${alert ? "bg-red-500/20 text-red-300" : "bg-panel2 text-muted"}`}
    >
      {n}
    </span>
  );
}

function Header({ run, onClose }: { run: Run; onClose: () => void }) {
  return (
    <header className="flex shrink-0 flex-col gap-3 border-b border-line px-3 pt-3 pb-3 sm:px-5">
      <div className="flex items-center gap-2">
        <span className="rounded-md border border-line bg-panel px-2 py-0.5 text-xs">
          <RunStatusDot run={run} />
        </span>
        <span className="truncate font-mono text-xs text-muted" title={run.id}>
          <span className="sm:hidden">{shortId(run.id)}</span>
          <span className="hidden sm:inline">{run.id}</span>
        </span>
        <div className="ml-auto flex shrink-0 items-center gap-2">
          <CancelControl run={run} />
          <CloseButton onClose={onClose} />
        </div>
      </div>
      <h2 className="text-lg leading-snug font-semibold break-words text-fg">{run.name}</h2>
      <dl className="flex flex-wrap items-center gap-x-0 gap-y-1.5 text-xs">
        <Meta label="Owner">
          <span className="font-mono">{run.owner}</span>
        </Meta>
        <Meta label="Harness">
          <span className="inline-flex items-center gap-1.5">
            <HarnessIcon harness={run.harness} size={18} />
            {HARNESS_LABELS[run.harness]}
          </span>
        </Meta>
        <Meta label="Repo">{run.repo ? <RepoLink repo={run.repo} /> : "–"}</Meta>
        <Meta label="Duration">
          <LiveDuration run={run} />
        </Meta>
        <Meta label="Tokens">{formatTokens(run.tokens_used)}</Meta>
        <Meta label="Cost">
          <span title={costTitle(run.cost_complete)} className={run.cost_complete ? "" : "text-amber-300"}>
            {costLabel(run)}
            {!run.cost_complete && " (lower bound)"}
          </span>
        </Meta>
        <Meta label="Created">
          <RelTime iso={run.created_at} />
        </Meta>
      </dl>
      {isUnsafeRuntime(run) && (
        <p className="rounded border border-amber-500/40 bg-amber-500/10 px-2 py-1 text-xs text-amber-200">
          <strong>Unsafe runtime.</strong> The sandbox is a plain container ({run.runtime}), not gVisor, and shares the host&apos;s
          kernel.
        </p>
      )}
      <Lineage run={run} />
      <StateNote run={run} />
    </header>
  );
}

// Explains a state the status alone does not.
function StateNote({ run }: { run: Run }) {
  if (run.error) {
    return (
      <p className="max-h-32 overflow-y-auto rounded border border-red-500/40 bg-red-500/10 px-2 py-1 font-mono text-xs break-words whitespace-pre-wrap text-red-300">
        {run.error}
      </p>
    );
  }
  let note = "";
  if (isCancelling(run)) note = "Cancellation requested. The agent is being stopped; if it finishes first, the run keeps that outcome.";
  else if (run.status === "queued") note = queueNote(run);
  else if (run.cancel_requested && run.status !== "cancelled") note = "The agent submitted its result before the cancellation took effect.";
  else if (run.status === "needs_input") note = "The agent needs input to go on, see the result. An answer continues in a new run.";
  return note && <p className="text-xs text-muted">{note}</p>;
}

function queueNote({ queue, owner }: Run): string {
  switch (queue?.waits_for) {
    case "slot":
      return `Number ${queue.position} in the queue. Only a limited number of runs work at once.`;
    case "snapshot":
      return "Waiting for the earlier run's snapshot to be saved.";
    case "daily_limit":
      return `Waiting for running runs of ${owner} to end: they may use up the rest of today's limit.`;
    default:
      return "Waiting to start.";
  }
}

function Meta({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="flex min-w-0 items-center gap-1.5 border-line pr-3 not-first:border-l not-first:pl-3">
      <dt className="text-muted">{label}</dt>
      <dd className="min-w-0 font-medium break-words text-fg">{children}</dd>
    </div>
  );
}

// Builds the address itself, so text from a run can only ever choose a path on github.com.
function GitHubLink({ path, children }: { path: string; children: ReactNode }) {
  return (
    <a
      href={`https://github.com/${path.split("/").map(encodeURIComponent).join("/")}`}
      target="_blank"
      rel="noopener noreferrer"
      className="break-words text-accent hover:underline"
    >
      {children}
    </a>
  );
}

function RepoLink({ repo }: { repo: string }) {
  return <GitHubLink path={repo}>{repo}</GitHubLink>;
}

function CancelControl({ run }: { run: Run }) {
  const [state, action, pending] = useActionState(cancelRun, {});
  if (hasEnded(run.status)) return null;
  if (!run.allowed_actions.includes("cancel")) return <span className="text-xs text-muted">You cannot cancel this run</span>;
  if (run.cancel_requested) return null;
  return (
    <form
      action={action}
      onSubmit={(e) => {
        if (!confirm("Cancel this run? Its sandbox is deleted. Its conversation and files are kept for a follow-up.")) e.preventDefault();
      }}
      className="flex items-center gap-2"
    >
      {state.error && (
        <p role="alert" className="text-xs text-red-400">
          {state.error}
        </p>
      )}
      <input type="hidden" name="id" value={run.id} />
      <button
        disabled={pending}
        className="h-8 rounded-md border border-red-500/60 bg-red-500/10 px-3 text-sm whitespace-nowrap text-red-200 hover:bg-red-500/20 disabled:opacity-50"
      >
        {pending ? "Cancelling…" : "Cancel run"}
      </button>
    </form>
  );
}

function Timeline({ run, events }: { run: Run; events: RunEvent[] }) {
  // A finished Codex item replaces its "running…" row.
  const visible = useMemo(() => {
    const completed = new Set(events.map(harnessEvent).filter((e) => e.type === "item.completed").map((e) => e.item?.id));
    return events.filter((ev) => {
      const e = harnessEvent(ev);
      return e.type !== "item.started" || !completed.has(e.item?.id);
    });
  }, [events]);
  const repeated = useMemo(() => repeatedResults(events), [events]);

  return (
    <div className="rounded-lg border border-line bg-panel">
      {run.prompt && (
        <div className="max-h-60 overflow-y-auto border-b border-line bg-panel2 px-3 py-2 text-sm break-words whitespace-pre-wrap">
          <span className="mr-2 font-mono text-xs text-accent">prompt</span>
          {run.prompt}
        </div>
      )}
      <div className="px-2 py-1">
        {visible.length === 0 && <p className="px-1 py-1 font-mono text-xs text-muted">no events yet</p>}
        {visible.map((ev) => (
          <EventItem key={ev.id} ev={ev} hideResultText={repeated.has(ev.id)} />
        ))}
      </div>
    </div>
  );
}

function Result({ run, events, complete }: { run: Run; events: RunEvent[]; complete: boolean }) {
  const message = useMemo(() => lastMessage(events), [events]);
  return (
    <div className="flex flex-col gap-3">
      <Submitted run={run} />
      <Section title={hasEnded(run.status) ? "Final message" : "Latest message"}>
        {message ? (
          <p className="text-sm break-words whitespace-pre-wrap text-fg">{message}</p>
        ) : (
          <p className="text-sm text-muted">{complete ? "The agent sent no message." : "No message yet."}</p>
        )}
      </Section>
      {run.repo && <GitHubSection repo={run.repo} events={events} />}
    </div>
  );
}

function Submitted({ run }: { run: Run }) {
  const { result } = run;
  if (!result) {
    return (
      <Section title="Result">
        <p className="text-sm text-muted">{hasEnded(run.status) ? "The agent did not submit a result." : "Not submitted yet."}</p>
      </Section>
    );
  }
  const text = result.answer ?? result.report;
  return (
    <>
      <Section title={result.status === "needs_input" ? "Needs input" : "Summary"}>
        <p className="text-sm break-words whitespace-pre-wrap text-fg">{result.summary}</p>
      </Section>
      {text && (
        <Section title={result.answer ? "Answer" : "Report"}>
          <p className="text-sm break-words whitespace-pre-wrap text-fg">{text}</p>
        </Section>
      )}
      {result.pull_request && run.repo && (
        <Section title="Pull request">
          <p className="text-sm">
            <GitHubLink path={`${run.repo}/pull/${result.pull_request.number}`}>
              {run.repo}#{result.pull_request.number}
            </GitHubLink>
          </p>
          <p className="mt-1 text-xs break-words text-muted">
            {result.pull_request.checked_commit ? (
              <>
                Checked on GitHub when the run ended: an open draft from{" "}
                {result.pull_request.checked_branch ? <span className="font-mono">{result.pull_request.checked_branch}</span> : "this run's branch"}, at
                commit{" "}
                <span className="font-mono">{result.pull_request.checked_commit.slice(0, 7)}</span>. It may have changed since.
              </>
            ) : (
              "Reported by the agent, not checked."
            )}
          </p>
        </Section>
      )}
    </>
  );
}

function Section({ title, children }: { title: ReactNode; children: ReactNode }) {
  return (
    <section className="rounded-lg border border-line bg-panel">
      <h3 className="flex items-center gap-2 border-b border-line px-3 py-2 text-sm font-medium">{title}</h3>
      <div className="px-3 py-2">{children}</div>
    </section>
  );
}

function GitHubSection({ repo, events }: { repo: string; events: RunEvent[] }) {
  const { branches, prHeads, prNumbers } = useMemo(() => githubWork(repo, events), [repo, events]);
  if (branches.length === 0 && prHeads.length === 0) {
    return (
      <Section title="GitHub">
        <p className="text-sm text-muted">No branches pushed and no pull requests opened.</p>
      </Section>
    );
  }
  return (
    <Section title="GitHub">
      <dl className="grid grid-cols-[max-content_1fr] gap-x-6 gap-y-2 text-sm">
        <dt className="text-muted">Pushed branches</dt>
        <dd className="flex min-w-0 flex-col font-mono text-xs leading-5">
          {branches.length === 0 && "–"}
          {branches.map((b) => (
            <GitHubLink key={b} path={`${repo}/tree/${b}`}>
              {b}
            </GitHubLink>
          ))}
        </dd>
        <dt className="text-muted">Pull requests</dt>
        <dd className="flex min-w-0 flex-col font-mono text-xs leading-5">
          {prHeads.length === 0 && "–"}
          {prNumbers.map((n) => (
            <GitHubLink key={n} path={`${repo}/pull/${n}`}>
              #{n} (link found in the agent&apos;s output)
            </GitHubLink>
          ))}
          {prHeads.map((h) => (
            <span key={h} className="break-words text-muted">
              requested from {h}
            </span>
          ))}
        </dd>
      </dl>
      <p className="mt-2 text-xs text-muted">Requests passed on to GitHub, which may still have refused them.</p>
    </Section>
  );
}

function NetworkPanel({ run, egress }: { run: Run; egress: RunEvent[] }) {
  const by = (decision: EgressPayload["decision"]) => egress.filter((e) => e.payload.decision === decision);
  const denied = by("denied");
  const flagged = by("flagged");
  const allowed = by("allowed");
  return (
    <div className="flex flex-col gap-3">
      {run.network && <NetworkPolicy network={run.network} run={run} />}
      <section className="rounded-lg border border-line bg-panel">
        <h3 className="flex items-center gap-2 border-b border-line px-3 py-2 text-sm font-medium">
          Blocked <Count n={denied.length} alert={denied.length > 0} />
        </h3>
        {denied.length === 0 ? (
          <p className="px-3 py-2 text-xs text-muted">No blocked requests.</p>
        ) : (
          <EgressList events={denied} tone="text-red-300" />
        )}
      </section>
      {flagged.length > 0 && (
        <section className="rounded-lg border border-line bg-panel">
          <h3 className="flex items-center gap-2 border-b border-line px-3 py-2 text-sm font-medium">
            Flagged, but let through <Count n={flagged.length} />
          </h3>
          <EgressList events={flagged} tone="text-amber-300" />
        </section>
      )}
      {allowed.length > 0 && (
        <details className="rounded-lg border border-line bg-panel">
          <summary className="px-3 py-2 text-sm">Allowed ({allowed.length})</summary>
          <div className="border-t border-line">
            <EgressList events={allowed} tone="text-fg" />
          </div>
        </details>
      )}
    </div>
  );
}

function NetworkPolicy({ network: { policy, allowed_hosts }, run }: { network: Network; run: Run }) {
  return (
    <section className="rounded-lg border border-line bg-panel">
      <h3 className="flex flex-wrap items-center gap-x-2 border-b border-line px-3 py-2 text-sm font-medium">
        Network policy {policy && <span className="min-w-0 font-mono text-xs break-all text-muted">{policy}</span>}
      </h3>
      {allowed_hosts.length > 0 && (
        <ul className="border-b border-line/60 px-3 py-1.5 font-mono text-xs leading-5 break-all">
          {allowed_hosts.map((h) => (
            <li key={h}>{h}</li>
          ))}
        </ul>
      )}
      <p className="px-3 py-2 text-xs text-muted">
        {allowed_hosts.length > 0 ? "Only these hosts can be reached, on port 443," : "No host can be reached,"} besides the model API and the
        run&apos;s repository.{" "}
        {run.repo_config?.found ? (
          <>
            Fixed when the run started, with the repository&apos;s <RepoConfigFile run={run} />.
          </>
        ) : run.repo && !run.repo_config && !hasEnded(run.status) ? (
          "The repository's .terrarium.yaml is read when the run starts and can still change this."
        ) : (
          "Fixed when the run was created."
        )}
      </p>
    </section>
  );
}

function RepoConfigFile({ run: { repo, repo_config } }: { run: Run }) {
  if (!repo || !repo_config) return "–";
  const { commit, found } = repo_config;
  if (!commit) return "none: the repository had no commits";
  const at = <span title={commit}>{commit.slice(0, 7)}</span>;
  return found ? (
    <GitHubLink path={`${repo}/blob/${commit}/.terrarium.yaml`}>.terrarium.yaml at commit {at}</GitHubLink>
  ) : (
    <>none at commit {at}</>
  );
}

const VIA = { connect: "", inference: "model API", github: "GitHub" };

function EgressList({ events, tone }: { events: RunEvent[]; tone: string }) {
  return (
    <ul>
      {events.map((e) => {
        const p = e.payload as unknown as EgressPayload;
        return (
          <li key={e.id} className="border-b border-line/60 px-3 py-1.5 font-mono text-xs break-words last:border-0">
            <div className={tone}>{p.host ?? VIA[p.via]}</div>
            <div className="text-muted">
              {p.via} {p.method} {p.path}
            </div>
            {p.reason && (
              <div className="text-muted/80">
                {egressReason(p.reason)}
                {p.server_name && `: ${p.server_name}`}
                {p.rules && ` (${p.rules.join(", ")})`}
              </div>
            )}
            {p.excerpt && <div className="text-muted/80">“{p.excerpt}”</div>}
          </li>
        );
      })}
    </ul>
  );
}

function Details({ run }: { run: Run }) {
  const time = (iso?: string) => (iso ? <LocalTime iso={iso} /> : "–");
  const rows: [string, ReactNode][] = [
    ["ID", run.id],
    ["Name", run.name],
    ["Owner", run.owner],
    ["Status", `${run.status}${isCancelling(run) ? " (cancellation requested)" : ""}`],
    ["Harness", HARNESS_LABELS[run.harness]],
    ["Repo", run.repo ? <RepoLink repo={run.repo} /> : "–"],
    ["Sandbox", run.sandbox],
    ["Repo config", <RepoConfigFile key="repo-config" run={run} />],
    ["Model", run.model ?? "harness default"],
    ["Runtime", run.runtime ? `${run.runtime} (${isUnsafeRuntime(run) ? "plain container, unsafe" : "gVisor"})` : "–"],
    ["Tokens", run.tokens_used.toLocaleString("en-US")],
    [
      "Cost",
      <>
        {costLabel(run)} <span className="text-muted">— {costTitle(run.cost_complete)}</span>
      </>,
    ],
    ["Duration", <LiveDuration key="duration" run={run} />],
    ["Created", time(run.created_at)],
    ["Started", time(run.started_at)],
    ["Ended", time(run.ended_at)],
    ["Snapshot", <SnapshotState key="snapshot" run={run} />],
    ["Follow-up of", run.follow_up ? <RunLink key="before" id={run.follow_up.of} /> : "–"],
    ...(run.follow_up
      ? ([
          ["Started with", inheritedText(run.follow_up)],
          ["Earlier branch", run.follow_up.branch ?? "–"],
        ] satisfies [string, ReactNode][])
      : []),
    ["Continued in", run.follow_ups ? <RunLinks key="after" ids={run.follow_ups} /> : "–"],
    ["Error", run.error ?? "–"],
  ];
  return (
    <dl className="grid grid-cols-[max-content_1fr] gap-x-6 gap-y-2 rounded-lg border border-line bg-panel p-4 text-sm">
      {rows.map(([k, v]) => (
        <div key={k} className="contents">
          <dt className="text-muted">{k}</dt>
          <dd className="min-w-0 font-mono text-xs leading-5 break-words text-fg">{v}</dd>
        </div>
      ))}
    </dl>
  );
}

function SnapshotState({ run }: { run: Run }) {
  if (!run.snapshot) return "–";
  const { status, reason, size_bytes = 0, expires_at = "" } = run.snapshot;
  switch (status) {
    case "pending":
      return "being saved";
    case "available":
      return (
        <>
          {formatBytes(size_bytes)}, kept until <LocalTime iso={expires_at} />
          {run.allowed_actions.includes("download_snapshot") && <SnapshotDownload id={run.id} />}
        </>
      );
    case "missing":
      return `none: ${reason}`;
    case "expired":
      return (
        <>
          deleted after 30 days, on <LocalTime iso={expires_at} />
        </>
      );
  }
}

function SnapshotDownload({ id }: { id: string }) {
  return (
    <div className="mt-1 font-sans">
      <a
        href={`/api/runs/${encodeURIComponent(id)}/snapshot`}
        className="inline-flex h-8 items-center rounded-md border border-line bg-panel2 px-3 text-sm text-fg hover:border-accent"
      >
        Download (.tar.gz)
      </a>
      <p className="mt-1 text-amber-200">
        Do not trust the content: an agent wrote it. Links in it can point outside the directory you unpack it in, and git hooks, project
        settings and scripts can run commands. Unpack it in an empty directory inside a container or VM.
      </p>
      <p className="mt-1 text-muted">The run&apos;s timeline shows who downloaded it, and why if a download breaks off.</p>
    </div>
  );
}

// Keep the newest events in view while the viewer is already at the bottom of the drawer.
function useFollowTail(ref: RefObject<HTMLDivElement | null>, count: number) {
  const atBottom = useRef(true);
  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    const onScroll = () => {
      atBottom.current = el.scrollTop + el.clientHeight >= el.scrollHeight - 120;
    };
    el.addEventListener("scroll", onScroll, { passive: true });
    return () => el.removeEventListener("scroll", onScroll);
  }, [ref]);
  useEffect(() => {
    const el = ref.current;
    if (el && count > 0 && atBottom.current) el.scrollTo({ top: el.scrollHeight });
  }, [ref, count]);
}

function ConnDot({ conn }: { conn: Conn }) {
  const color = { connecting: "text-amber-300", live: "text-emerald-300", reconnecting: "text-amber-300", ended: "text-muted" }[conn];
  return (
    <span className={color} title={conn}>
      ● <span className="sr-only sm:not-sr-only">{conn}</span>
    </span>
  );
}
