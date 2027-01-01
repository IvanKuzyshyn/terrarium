"use client";

import { useActionState } from "react";
import { changePassword } from "@/app/actions";

const FIELDS = [
  { name: "current", label: "Current password", autoComplete: "current-password", minLength: undefined },
  { name: "new", label: "New password", autoComplete: "new-password", minLength: 15 },
  { name: "repeat", label: "New password again", autoComplete: "new-password", minLength: 15 },
];

export function PasswordForm() {
  const [state, action, pending] = useActionState(changePassword, {});
  return (
    <form action={action} className="flex max-w-sm flex-col gap-3">
      {FIELDS.map((f) => (
        <label key={f.name} className="flex flex-col gap-1 text-sm text-muted">
          {f.label}
          <input
            name={f.name}
            type="password"
            autoComplete={f.autoComplete}
            minLength={f.minLength}
            required
            className="rounded border border-line bg-panel px-3 py-2 font-mono text-sm text-fg outline-none focus:border-accent"
          />
        </label>
      ))}
      <button
        disabled={pending}
        className="self-start rounded bg-accent px-3 py-2 text-sm font-medium text-black disabled:opacity-50"
      >
        {pending ? "Changing…" : "Change password"}
      </button>
      {state.error && (
        <p role="alert" className="text-sm text-red-400">
          {state.error}
        </p>
      )}
    </form>
  );
}
