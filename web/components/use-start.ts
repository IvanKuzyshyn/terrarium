import { unstable_rethrow } from "next/navigation";
import { useState, useTransition, type FormEvent } from "react";
import type { ActionState } from "@/app/actions";

// Not randomUUID: browsers offer it only over https or on localhost.
const newKey = () => Array.from(crypto.getRandomValues(new Uint32Array(4)), (n) => n.toString(16).padStart(8, "0")).join("");

// Submits a form that starts a run, with an idempotency key. The action redirects if it succeeds.
export function useStart(action: (form: FormData) => Promise<ActionState>) {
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
        state = await action(form);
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
  return { submit, error, pending };
}
