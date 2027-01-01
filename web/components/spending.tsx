import { LocalTime } from "@/components/live";
import { formatUsd } from "@/lib/format";
import type { Spending } from "@/lib/types";

// What the viewer's runs have cost today, and what follows once the limit is reached.
export function SpendingNote({ spending }: { spending: Spending }) {
  const reached = spending.used_usd >= spending.limit_usd;
  return (
    <p className={`text-sm ${reached ? "text-amber-200" : "text-muted"}`} title="Estimate from API list prices. Days are in UTC.">
      You have used {formatUsd(spending.used_usd)} of your {formatUsd(spending.limit_usd)} for today.
      {reached && (
        <>
          {" "}
          You can start runs again on <LocalTime iso={spending.resets_at} />.
        </>
      )}
    </p>
  );
}
