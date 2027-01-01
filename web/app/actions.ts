"use server";

import { headers } from "next/headers";
import { redirect } from "next/navigation";
import { revalidatePath } from "next/cache";
import * as api from "@/lib/api";
import { clearAuth, setAuth } from "@/lib/auth";

export interface ActionState {
  error?: string;
  status?: number; // of the API's error response
}

// Only API errors become inline messages; redirects and unexpected errors must propagate.
async function attempt(fn: () => Promise<unknown>): Promise<ActionState> {
  try {
    await fn();
    return {};
  } catch (e) {
    if (e instanceof api.ApiError) return { error: e.message, status: e.status };
    throw e;
  }
}

function field(form: FormData, name: string): string {
  const v = form.get(name);
  return typeof v === "string" ? v.trim() : "";
}

export async function login(_: ActionState, form: FormData): Promise<ActionState> {
  const requested = field(form, "name");
  if (!requested) return { error: "Enter a user name." };
  let user: { name: string; token: string };
  try {
    user = await api.login(requested, (await headers()).get("host") ?? "");
  } catch (e) {
    if (e instanceof api.ApiError) return { error: e.message };
    return { error: `API unreachable at ${api.API_URL}.` };
  }
  await setAuth(user);
  redirect("/");
}

export async function logout(): Promise<void> {
  await clearAuth();
  redirect("/login");
}

// Form encoding turns line breaks into CRLF.
const prompt = (form: FormData) => field(form, "prompt").replaceAll("\r\n", "\n");

export async function startRun(form: FormData): Promise<ActionState> {
  let id = "";
  const state = await attempt(async () => {
    const run = await api.createRun(
      {
        name: field(form, "name"),
        harness: field(form, "harness"),
        prompt: prompt(form),
        preset: field(form, "preset"),
        repo: field(form, "repo") || undefined,
        model: field(form, "model") || undefined,
      },
      field(form, "key"),
    );
    id = run.id;
  });
  if (state.error) return state;
  redirect(`/?run=${encodeURIComponent(id)}`, "replace");
}

export async function followUp(form: FormData): Promise<ActionState> {
  let id = "";
  const state = await attempt(async () => {
    const run = await api.followUp(field(form, "id"), { prompt: prompt(form), start_clean: form.has("start_clean") }, field(form, "key"));
    id = run.id;
  });
  if (state.error) return state;
  redirect(`/?run=${encodeURIComponent(id)}`);
}

export async function cancelRun(_: ActionState, form: FormData): Promise<ActionState> {
  const state = await attempt(() => api.cancelRun(field(form, "id")));
  revalidatePath("/");
  return state;
}
