"use client";

import { unstable_rethrow } from "next/navigation";
import { useState, useTransition, type FormEvent, type ReactNode } from "react";
import { startRun, type ActionState } from "@/app/actions";
import { HARNESS_LABELS } from "@/components/harness-icon";
import { HARNESSES } from "@/lib/types";

const CONTROL = "w-full rounded-md border border-line bg-panel px-3 py-2 text-sm text-fg outline-none focus:border-accent";

// Not randomUUID: browsers offer it only over https or on localhost.
const newKey = () => Array.from(crypto.getRandomValues(new Uint32Array(4)), (n) => n.toString(16).padStart(8, "0")).join("");

export function RunForm({ presets }: { presets: string[] }) {
  // Kept after a failed attempt, which may have started the run even though no answer arrived.
  const [key, setKey] = useState(newKey);
  const [error, setError] = useState("");
  const [pending, startTransition] = useTransition();

  // Not a form action: React would clear the fields after a failed attempt.
  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    if (pending) return;
    const form = new FormData(e.currentTarget);
    form.set("key", key);
    startTransition(async () => {
      let state: ActionState;
      try {
        state = await startRun(form);
      } catch (err) {
        unstable_rethrow(err);
        state = { error: "No answer from the server.", status: 502 };
      }
      if (state.status === 409) {
        setKey(newKey());
        setError("An earlier attempt already started a run with different settings; see Runs. Submit again to start another one.");
      } else if (state.status && state.status >= 500) {
        setError(`${state.error} The run may have started anyway. Trying again without changes is safe: it will not start a second one.`);
      } else {
        setError(state.error ?? "");
      }
    });
  };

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
        <Field label="Preset" hint="Sets the limits and the hosts the sandbox may reach.">
          <select name="preset" defaultValue="default" className={CONTROL}>
            {presets.map((p) => (
              <option key={p}>{p}</option>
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
