import "server-only";

import { redirect } from "next/navigation";
import { requireAuth } from "./auth";
import type { CreateRun, Run, RunList } from "./types";

export const API_URL = (process.env.TERRARIUM_API_URL || "http://127.0.0.1:8080").replace(/\/$/, "");

export class ApiError extends Error {
  constructor(
    public status: number,
    message: string,
  ) {
    super(message);
  }
}

async function errorFrom(res: Response): Promise<ApiError> {
  let message = res.statusText || `HTTP ${res.status}`;
  try {
    const body = (await res.json()) as { error?: string };
    if (body.error) message = body.error;
  } catch {
    // Non-JSON error body; keep the status text.
  }
  return new ApiError(res.status, `${res.status}: ${message}`);
}

export async function apiRaw(token: string, path: string, init: RequestInit = {}): Promise<Response> {
  const headers = new Headers(init.headers);
  headers.set("Authorization", `Bearer ${token}`);
  if (init.body) headers.set("Content-Type", "application/json");
  return fetch(`${API_URL}${path}`, { ...init, headers, cache: "no-store" });
}

async function api<T>(path: string, init: RequestInit = {}): Promise<T> {
  const { token } = await requireAuth();
  const res = await apiRaw(token, path, init).catch(() => {
    throw new ApiError(502, "The Terrarium API is unreachable.");
  });
  // A revoked or rotated token: send the user back to log in again.
  if (res.status === 401) redirect("/login?expired=1");
  if (!res.ok) throw await errorFrom(res);
  return (await res.json()) as T;
}

// login creates the user on first use. host is what the browser addressed; the API only serves
// logins for allowed hosts (localhost by default).
export async function login(name: string, host: string): Promise<{ name: string; token: string }> {
  const res = await fetch(`${API_URL}/login`, {
    method: "POST",
    headers: { "Content-Type": "application/json", "X-Forwarded-Host": host },
    body: JSON.stringify({ name }),
    cache: "no-store",
  });
  if (!res.ok) throw await errorFrom(res);
  return (await res.json()) as { name: string; token: string };
}

// `search` is the query string built by `apiSearch` in lib/query.ts.
export const listRuns = (search: string) => api<RunList>(`/runs?${search}`);
export const getRun = (id: string) => api<Run>(`/runs/${encodeURIComponent(id)}`);
export const listPresets = async () => (await api<{ presets: { name: string }[] }>("/presets")).presets.map((p) => p.name);

export const createRun = (body: CreateRun, idempotencyKey: string) =>
  api<Run>("/runs", { method: "POST", headers: { "Idempotency-Key": idempotencyKey }, body: JSON.stringify(body) });

export const followUp = (id: string, body: { prompt: string; start_clean: boolean }, idempotencyKey: string) =>
  api<Run>(`/runs/${encodeURIComponent(id)}/follow-up`, {
    method: "POST",
    headers: { "Idempotency-Key": idempotencyKey },
    body: JSON.stringify(body),
  });

export const cancelRun = (id: string) => api<Run>(`/runs/${encodeURIComponent(id)}/cancel`, { method: "POST" });
