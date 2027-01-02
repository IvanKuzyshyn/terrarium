"use client";

import type { ReactNode } from "react";
import { startRun } from "@/app/actions";
import { HARNESS_LABELS } from "@/components/harness-icon";
import { useStart } from "@/components/use-start";
import { HARNESSES } from "@/lib/types";

const CONTROL = "w-full rounded-md border border-line bg-panel px-3 py-2 text-sm text-fg outline-none focus:border-accent";

export function RunForm({ sandboxes }: { sandboxes: string[] }) {
  const { submit, error, pending } = useStart(startRun);
  return (
    <form onSubmit={submit} className="flex flex-col gap-4">
      <Field label="Name">
        <input name="name" required maxLength={120} autoFocus autoComplete="off" placeholder="Fix the flaky checkout test" className={CONTROL} />
      </Field>
      <Field label="Prompt">
        <textarea name="prompt" required rows={8} placeholder="What should the agent do?" className={`${CONTROL} resize-y`} />
      </Field>
      <div className="grid gap-4 sm:grid-cols-2">
        <Field label="Harness">
          <select name="harness" className={CONTROL}>
            {HARNESSES.map((h) => (
              <option key={h} value={h}>
                {HARNESS_LABELS[h]}
              </option>
            ))}
          </select>
        </Field>
        <Field
          label="Sandbox"
          hint="Sets the limits, the tools and the hosts the agent may reach. A repository can choose one in its .terrarium.yaml, if the operator lets it."
        >
          <select name="sandbox" className={CONTROL}>
            <option value="">{"default, or the repository's choice"}</option>
            {sandboxes.map((s) => (
              <option key={s}>{s}</option>
            ))}
          </select>
        </Field>
        <Field label="Repository (optional)" hint="A GitHub repository to clone. The operator lists the allowed ones in TERRARIUM_GITHUB_REPOS.">
          <input name="repo" autoComplete="off" autoCapitalize="none" spellCheck={false} placeholder="owner/name" className={CONTROL} />
        </Field>
        <Field label="Model (optional)" hint="Empty: the harness default.">
          <input name="model" autoComplete="off" autoCapitalize="none" spellCheck={false} placeholder="claude-sonnet-5-5" className={CONTROL} />
        </Field>
      </div>
      {error && (
        <p role="alert" className="rounded border border-red-500/40 bg-red-500/10 px-3 py-2 text-sm break-words text-red-300">
          {error}
        </p>
      )}
      <button disabled={pending} className="self-start rounded-md bg-accent px-4 py-2 text-sm font-medium text-black disabled:opacity-50">
        {pending ? "Starting…" : "Start run"}
      </button>
    </form>
  );
}

function Field({ label, hint, children }: { label: string; hint?: string; children: ReactNode }) {
  return (
    <label className="flex flex-col gap-1 text-sm">
      <span className="text-fg">{label}</span>
      {children}
      {hint && <span className="text-xs text-muted">{hint}</span>}
    </label>
  );
}
