import { formatTokens, formatUsd } from "@/lib/format";
import type { Run } from "@/lib/types";

const ESTIMATE_NOTE =
  "Estimate from API list prices. The vendor's invoice is authoritative.";
const INCOMPLETE_NOTE = "Lower bound: some requests used models that have no price in the price table.";

export function costTitle(complete: boolean): string {
  return complete ? ESTIMATE_NOTE : `${INCOMPLETE_NOTE} ${ESTIMATE_NOTE}`;
}

export function costLabel(r: Pick<Run, "cost_usd" | "cost_complete">): string {
  return `${r.cost_complete ? "≈" : "≥"} ${formatUsd(r.cost_usd)}`;
}

// Tokens are the primary figure; the dollar value is an estimate and shown secondary.
export function Cost({ run }: { run: Pick<Run, "tokens_used" | "cost_usd" | "cost_complete"> }) {
  return (
    <span className="inline-flex flex-col leading-tight" title={costTitle(run.cost_complete)}>
      <span className="tabular-nums text-fg">{formatTokens(run.tokens_used)} tok</span>
      <span className={`text-xs tabular-nums ${run.cost_complete ? "text-muted" : "text-amber-300/90"}`}>
        {costLabel(run)}
      </span>
    </span>
  );
}
