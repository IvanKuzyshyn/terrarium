import "server-only";

import { redirect } from "next/navigation";
import { requireAuth } from "./auth";
import type { ApiToken, CreateRun, Delivery, Run, RunList, Spending } from "./types";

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
  // The session has ended: send the user back to log in again.
  if (res.status === 401) redirect("/login?expired=1");
  if (!res.ok) throw await errorFrom(res);
  return (res.status === 204 ? undefined : await res.json()) as T;
}

// host is what the browser addressed; the API only serves logins for allowed hosts (localhost by
// default). previous_token is the last session token this browser had.
export async function login(
  credentials: { name: string; password: string; previous_token?: string },
  host: string,
): Promise<{ name: string; token: string }> {
  const res = await fetch(`${API_URL}/login/password`, {
    method: "POST",
    headers: { "Content-Type": "application/json", "X-Forwarded-Host": host },
    body: JSON.stringify(credentials),
    cache: "no-store",
  });
  if (!res.ok) throw await errorFrom(res);
  return (await res.json()) as { name: string; token: string };
}

export const logout = (token: string) => apiRaw(token, "/logout", { method: "POST" });

export const changePassword = (current_password: string, new_password: string) =>
  api<void>("/password", { method: "POST", body: JSON.stringify({ current_password, new_password }) });

export const listTokens = async () => (await api<{ tokens: ApiToken[] }>("/tokens")).tokens;
export const createToken = (name: string, expires_in_hours?: number) =>
  api<ApiToken & { token: string }>("/tokens", { method: "POST", body: JSON.stringify({ name, expires_in_hours }) });
export const deleteToken = (id: string) => api<void>(`/tokens/${encodeURIComponent(id)}`, { method: "DELETE" });

// `search` is the query string built by `apiSearch` in lib/query.ts.
export const listRuns = (search: string) => api<RunList>(`/runs?${search}`);
export const getRun = (id: string) => api<Run>(`/runs/${encodeURIComponent(id)}`);
export const listDeliveries = (limit: number, offset: number) =>
  api<{ deliveries: Delivery[]; total: number }>(`/trigger-deliveries?limit=${limit}&offset=${offset}`);
export const getSpending = async () => (await api<{ spending: Spending }>("/whoami")).spending;
export const listSandboxes = async () => (await api<{ sandboxes: { name: string }[] }>("/sandboxes")).sandboxes.map((s) => s.name);

export const createRun = (body: CreateRun, idempotencyKey: string) =>
  api<Run>("/runs", { method: "POST", headers: { "Idempotency-Key": idempotencyKey }, body: JSON.stringify(body) });

export const followUp = (id: string, body: { prompt: string; start_clean: boolean }, idempotencyKey: string) =>
  api<Run>(`/runs/${encodeURIComponent(id)}/follow-up`, {
    method: "POST",
    headers: { "Idempotency-Key": idempotencyKey },
    body: JSON.stringify(body),
  });

export const cancelRun = (id: string) => api<Run>(`/runs/${encodeURIComponent(id)}/cancel`, { method: "POST" });
