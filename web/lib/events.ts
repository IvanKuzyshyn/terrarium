// What a run's events say beyond the run itself. Agent output is untrusted: nothing here may become
// a link unless it is rebuilt from checked parts.
import type { EgressPayload, RunEvent } from "./types";

interface HarnessEvent {
  type?: string;
  subtype?: string;
  is_error?: boolean;
  result?: unknown;
  message?: { content?: unknown };
  item?: { id?: string; type?: string; text?: unknown };
}

export const harnessEvent = (ev: RunEvent): HarnessEvent => (ev.kind === "harness" && (ev.payload.event as HarnessEvent)) || {};

// The text of an agent message, or "" for any other event.
function messageText(ev: RunEvent): string {
  const e = harnessEvent(ev);
  if (e.type === "item.completed" && e.item?.type === "agent_message") return String(e.item.text ?? "");
  if (e.type !== "assistant" || !Array.isArray(e.message?.content)) return "";
  return e.message.content
    .filter((b) => b?.type === "text" && b.text)
    .map((b) => String(b.text))
    .join("\n");
}

const isSuccess = (e: HarnessEvent) => e.type === "result" && !e.is_error && e.subtype === "success" && typeof e.result === "string";

// The agent's last message, chosen like the server does when it decides the outcome
// (platform/internal/harness).
export function lastMessage(events: RunEvent[]): string {
  let last = "";
  for (const ev of events) {
    const e = harnessEvent(ev);
    last = (isSuccess(e) ? String(e.result) : messageText(ev)) || last;
  }
  return last;
}

// Claude's `result` usually repeats the last assistant text; these events need not show it again.
export function repeatedResults(events: RunEvent[]): Set<number> {
  const repeated = new Set<number>();
  let last = "";
  for (const ev of events) {
    const e = harnessEvent(ev);
    if (e.type === "result" && e.result === last) repeated.add(ev.id);
    last = messageText(ev) || last;
  }
  return repeated;
}

export interface GitHubWork {
  branches: string[];
  prHeads: string[];
  prNumbers: number[];
}

// Pushes and pull requests the gateway forwarded. It does not record GitHub's answer, so pull request
// numbers come from what the agent printed after asking for one.
export function githubWork(repo: string, events: RunEvent[]): GitHubWork {
  const branches = new Set<string>();
  const prHeads = new Set<string>();
  const prNumbers = new Set<number>();
  const url = new RegExp(`https://github\\.com/${repo.replaceAll(".", "\\.")}/pull/(\\d{1,9})(?!\\d)`, "gi");
  for (const ev of events) {
    const p = ev.payload as unknown as EgressPayload;
    if (ev.kind === "egress" && p.via === "github" && p.decision === "allowed") {
      for (const ref of p.refs ?? []) branches.add(ref.replace(/^refs\/heads\//, ""));
      if (p.head) prHeads.add(p.head);
    } else if (ev.kind === "harness" && prHeads.size > 0) {
      for (const m of JSON.stringify(ev.payload).matchAll(url)) prNumbers.add(Number(m[1]));
    }
  }
  return { branches: [...branches], prHeads: [...prHeads], prNumbers: [...prNumbers] };
}
