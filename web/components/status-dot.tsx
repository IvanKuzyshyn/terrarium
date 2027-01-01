import { capitalize } from "@/lib/format";
import { isCancelling, type Run } from "@/lib/types";

// The API's run statuses, plus "cancelling" for a run that was asked to stop but has not ended.
const DOT: Record<string, string> = {
  queued: "bg-slate-400",
  running: "bg-sky-400 animate-pulse",
  cancelling: "bg-orange-400 animate-pulse",
  succeeded: "bg-emerald-400",
  failed: "bg-red-500",
  needs_input: "bg-amber-400",
  cancelled: "bg-zinc-500",
};

const TEXT: Record<string, string> = {
  queued: "text-slate-300",
  running: "text-sky-300",
  cancelling: "text-orange-300",
  succeeded: "text-emerald-300",
  failed: "text-red-300",
  needs_input: "text-amber-300",
  cancelled: "text-zinc-400",
};

export function RunStatusDot({ run }: { run: Run }) {
  return <StatusDot status={isCancelling(run) ? "cancelling" : run.status} />;
}

export function StatusDot({ status, className = "" }: { status: string; className?: string }) {
  return (
    <span className={`inline-flex items-center gap-1.5 whitespace-nowrap ${TEXT[status] ?? "text-fg"} ${className}`}>
      <span aria-hidden className={`h-1.5 w-1.5 shrink-0 rounded-full ${DOT[status] ?? "bg-zinc-400"}`} />
      {capitalize(status.replace("_", " "))}
    </span>
  );
}
