"use client";

import { useActionState } from "react";
import { login } from "@/app/actions";

const INPUT = "rounded border border-line bg-panel px-3 py-2 font-mono text-sm text-fg outline-none focus:border-accent";

export function LoginForm() {
  const [state, action, pending] = useActionState(login, {});
  return (
    <form action={action} className="flex flex-col gap-3">
      <label className="flex flex-col gap-1 text-sm text-muted">
        User name
        <input
          name="name"
          autoComplete="username"
          autoCapitalize="none"
          spellCheck={false}
          autoFocus
          required
          maxLength={39}
          className={INPUT}
        />
      </label>
      <label className="flex flex-col gap-1 text-sm text-muted">
        Password
        <input name="password" type="password" autoComplete="current-password" required className={INPUT} />
      </label>
      <button
        disabled={pending}
        className="rounded bg-accent px-3 py-2 text-sm font-medium text-black disabled:opacity-50"
      >
        {pending ? "Logging in…" : "Log in"}
      </button>
      {state.error && (
        <p role="alert" className="text-sm text-red-400">
          {state.error}
        </p>
      )}
    </form>
  );
}
