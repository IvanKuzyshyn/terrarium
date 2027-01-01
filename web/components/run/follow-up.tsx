"use client";

import Link from "next/link";
import { useSearchParams } from "next/navigation";
import type { ReactNode } from "react";
import { followUp } from "@/app/actions";
import { useCurrentUser } from "@/components/current-user";
import { useStart } from "@/components/use-start";
import { shortId } from "@/lib/format";
import { parseQuery, uiHref } from "@/lib/query";
import { hasEnded, type FollowUp, type Run } from "@/lib/types";

// Outside the tabs, so that a text being written survives a look at the timeline.
export function FollowUpForm({ run }: { run: Run }) {
  const mine = useCurrentUser() === run.owner;
  const { submit, error, pending } = useStart(followUp);
  if (!hasEnded(run.status)) return null;
  if (!run.allowed_actions.includes("follow_up")) {
    return <p className="shrink-0 border-t border-line px-3 py-2 text-xs text-muted sm:px-5">You cannot follow up on this run.</p>;
  }
  const asks = run.status === "needs_input";
  const note = snapshotNote(run);
  return (
    <form onSubmit={submit} className="flex shrink-0 flex-col gap-2 border-t border-line bg-panel px-3 py-3 sm:px-5">
      <input type="hidden" name="id" value={run.id} />
      <textarea
        name="prompt"
        required
        rows={2}
        aria-label={asks ? "Answer" : "Follow-up"}
        placeholder={asks ? "Answer the agent. It goes on in a new run." : "What should the agent do next? It goes on in a new run."}
        className="max-h-60 min-h-10 w-full resize-y rounded-md border border-line bg-bg px-3 py-2 text-sm text-fg outline-none focus:border-accent"
      />
      {!mine && <p className="text-xs text-muted">This run belongs to {run.owner}. The new one will be yours and count toward your limits.</p>}
      {note && <p className="text-xs text-amber-200">{note}</p>}
      {error && (
        <p role="alert" className="rounded border border-red-500/40 bg-red-500/10 px-3 py-2 text-sm break-words text-red-300">
          {error}
        </p>
      )}
      <div className="flex items-center justify-between gap-3">
        <label
          className="flex items-center gap-2 text-xs text-muted"
          title="A new conversation in a clean workspace. The agent still gets the earlier prompts and results, and the branch."
        >
          <input type="checkbox" name="start_clean" className="accent-accent" />
          Start clean, without the earlier conversation and files
        </label>
        <button disabled={pending} className="h-8 shrink-0 rounded-md bg-accent px-3 text-sm font-medium text-black disabled:opacity-50">
          {pending ? "Starting…" : asks ? "Answer" : "Follow up"}
        </button>
      </div>
    </form>
  );
}

// A follow-up that never got a sandbox has no snapshot of its own, but what it should have continued is used.
function snapshotNote({ snapshot, follow_up, started_at }: Run): string {
  if (!snapshot || (follow_up && !started_at)) return "";
  const lost = "the agent will only get the earlier result and branch, not the conversation and files.";
  switch (snapshot.status) {
    case "expired":
      return `The snapshot has expired: ${lost}`;
    case "missing":
      return `There is no snapshot: ${lost}`;
    case "pending":
      return "The snapshot is still being saved. The new run waits for it.";
    default:
      return "";
  }
}

export function RunLink({ id }: { id: string }) {
  const params = useSearchParams();
  return (
    <Link href={uiHref({ ...parseQuery(params), run: id })} scroll={false} title={id} className="font-mono text-accent hover:underline">
      {shortId(id)}
    </Link>
  );
}

const INHERITED = {
  conversation: "the conversation and the workspace",
  workspace: "the workspace, without the conversation",
  result: "the earlier result and branch only",
};

export function inheritedText({ inherited, reason, start_clean }: FollowUp): string {
  if (!inherited) return "–";
  const why = reason ?? (start_clean ? "started clean" : "");
  return INHERITED[inherited] + (why && `: ${why}`);
}

// Which runs come before and after this one.
export function Lineage({ run }: { run: Run }) {
  const { follow_up: before, follow_ups: after = [] } = run;
  if (!before && after.length === 0) return null;
  return (
    <div className="flex flex-col gap-1 text-xs break-words text-muted">
      {before && (
        <p>
          Follow-up of <RunLink id={before.of} />
          {before.inherited && (
            <>
              . The agent started with <span className={before.reason ? "text-amber-200" : ""}>{inheritedText(before)}</span>
            </>
          )}
        </p>
      )}
      {after.length > 0 && (
        <p>
          Continued in <RunLinks ids={after} />
        </p>
      )}
    </div>
  );
}

export function RunLinks({ ids }: { ids: string[] }): ReactNode {
  return ids.map((id, i) => (
    <span key={id}>
      {i > 0 && ", "}
      <RunLink id={id} />
    </span>
  ));
}
