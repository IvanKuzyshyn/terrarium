import { SpendingNote } from "@/components/spending";
import { TopNav } from "@/components/top-nav";
import { getSpending, listSandboxes } from "@/lib/api";
import { requireAuth } from "@/lib/auth";
import { RunForm } from "./run-form";

export default async function NewRunPage() {
  const { name } = await requireAuth();
  const [sandboxes, spending] = await Promise.all([listSandboxes(), getSpending()]);
  return (
    <div className="min-h-screen">
      <TopNav user={name} />
      <main className="mx-auto flex max-w-3xl flex-col gap-5 px-3 py-5 sm:px-6">
        <div>
          <h1 className="text-xl font-semibold text-fg">Start a run</h1>
          <p className="text-sm text-muted">
            One agent works on one prompt in a new sandbox, which is removed at the end. Model usage is billed to this
            deployment&apos;s API key.
          </p>
          <SpendingNote spending={spending} />
        </div>
        <RunForm sandboxes={sandboxes} />
      </main>
    </div>
  );
}
