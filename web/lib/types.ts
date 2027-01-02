// Shapes from docs/contracts/api.md.

export const STATUSES = ["queued", "running", "succeeded", "failed", "needs_input", "cancelled"] as const;
export type RunStatus = (typeof STATUSES)[number];

const ENDED: RunStatus[] = ["succeeded", "failed", "needs_input", "cancelled"];
export const hasEnded = (status: RunStatus) => ENDED.includes(status);

export type Harness = "claude-code" | "codex";

export const HARNESSES: Harness[] = ["claude-code", "codex"];

// What the agent submitted. Its texts are untrusted: render them as text, never as HTML or Markdown.
export interface RunResult {
  status: RunStatus;
  summary: string;
  answer?: string;
  report?: string;
  // checked_*: the head commit and branch when the platform checked it; missing for runs from before it did.
  pull_request?: { number: number; checked_commit?: string; checked_branch?: string };
}

// What was kept of the workspace and transcript. Missing until the run has ended, and for older runs.
export interface Snapshot {
  status: "pending" | "available" | "missing" | "expired";
  reason?: string;
  size_bytes?: number;
  expires_at?: string;
}

export interface FollowUp {
  of: string;
  start_clean: boolean;
  branch?: string;
  // Missing until the sandbox is ready.
  inherited?: "conversation" | "workspace" | "result";
  reason?: string; // why it is less than the conversation, if that was not asked for
}

// Why a queued run has not started. The position counts the runs that wait for a slot.
export interface Queue {
  waits_for: "slot" | "snapshot" | "daily_limit";
  position?: number;
}

// Of the viewer's runs that started today (UTC).
export interface Spending {
  used_usd: number;
  limit_usd: number;
  resets_at: string;
}

// What the viewer may do with a run, as the API decides, if its status allows it.
export type Action = "cancel" | "follow_up" | "download_snapshot";

// What the run's sandbox can reach. The repository's config file can change it until repo_config is there. Without a policy it has none, or is from before that was recorded.
export interface Network {
  policy?: string;
  allowed_hosts: string[];
}

// Which version of the repository's .terrarium.yaml the settings are from. Without a commit the repository had none.
export interface RepoConfig {
  commit?: string;
  found: boolean;
}

export interface Run {
  id: string;
  owner: string; // a user, or trigger:<name>
  name: string;
  status: RunStatus;
  cancel_requested: boolean;
  harness: Harness;
  sandbox: string;
  repo?: string;
  model?: string;
  prompt?: string;
  error?: string;
  result?: RunResult;
  tokens_used: number;
  cost_usd: number;
  cost_complete: boolean;
  runtime?: string;
  network?: Network; // missing in lists
  repo_config?: RepoConfig; // missing until it was read when the run started
  snapshot?: Snapshot;
  follow_up?: FollowUp;
  follow_ups?: string[]; // missing in lists
  allowed_actions: Action[];
  queue?: Queue; // missing in lists
  created_at: string;
  started_at?: string;
  ended_at?: string;
}

// cancel_requested stays true after the end, whatever the outcome.
export const isCancelling = (run: Run) => run.cancel_requested && !hasEnded(run.status);

// Anything but gVisor is a plain container. Without a runtime there was no sandbox, or it was not recorded.
export const isUnsafeRuntime = (run: Run) => Boolean(run.runtime) && run.runtime !== "runsc";

export interface RunList {
  runs: Run[];
  total: number;
}

// What became of an event that a trigger received. event_id is untrusted.
export interface Delivery {
  id: number;
  trigger: string;
  event_id?: string;
  outcome: "started" | "duplicate" | "filtered" | "skipped" | "over_cap" | "refused";
  reason?: string; // why it started no run
  run_id?: string;
  created_at: string;
}

export interface CreateRun {
  name: string;
  harness: string;
  prompt: string;
  repo?: string;
  sandbox?: string;
  model?: string;
}

// The token itself is only in the answer that creates it.
export interface ApiToken {
  id: string;
  name: string;
  created_at: string;
  last_used_at?: string;
  expires_at?: string;
}

export type EventKind = "lifecycle" | "harness" | "stderr" | "egress" | "system";

export interface RunEvent {
  id: number;
  run_id: string;
  kind: EventKind | string;
  payload: Record<string, unknown>;
  ts: string;
}

export interface EgressPayload {
  decision: "allowed" | "denied" | "flagged";
  via: "connect" | "inference" | "github";
  host?: string;
  method?: string;
  path?: string;
  reason?: string;
  server_name?: string; // the host that TLS named instead
  rules?: string[]; // injection guard
  excerpt?: string;
  refs?: string[]; // git push
  head?: string; // pull request
}
