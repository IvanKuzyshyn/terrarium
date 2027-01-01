// The runs view state lives in the URL query string; this maps it to and from the API's listing
// parameters. Unknown values are dropped rather than forwarded, because the API rejects them.
import { STATUSES, type RunStatus } from "./types";

export const PAGE_SIZE = 50;

export interface RunsQuery {
  status: RunStatus[];
  page: number;
  run: string | null;
}

type Params = Record<string, string | string[] | undefined>;

function first(v: string | string[] | undefined): string {
  return (Array.isArray(v) ? v[0] : v) ?? "";
}

export function parseQuery(params: Params | URLSearchParams): RunsQuery {
  const get = (k: string) => (params instanceof URLSearchParams ? (params.get(k) ?? "") : first(params[k]));
  const status = get("status").split(",");
  const page = Number(get("page"));
  return {
    // Keep a canonical order so equal filters produce equal URLs.
    status: STATUSES.filter((s) => status.includes(s)),
    page: Number.isInteger(page) && page > 1 && page <= 1_000_000 ? page : 1,
    run: get("run") || null,
  };
}

// The UI URL; defaults are omitted to keep links short.
export function uiHref(query: RunsQuery): string {
  const p = new URLSearchParams();
  if (query.status.length) p.set("status", query.status.join(","));
  if (query.page > 1) p.set("page", String(query.page));
  if (query.run) p.set("run", query.run);
  const s = p.toString();
  return s ? `/?${s}` : "/";
}

export function apiSearch(query: RunsQuery): string {
  const p = new URLSearchParams({ limit: String(PAGE_SIZE), offset: String((query.page - 1) * PAGE_SIZE) });
  if (query.status.length) p.set("status", query.status.join(","));
  return p.toString();
}
