import Link from "next/link";
import { AutoRefresh } from "@/components/auto-refresh";
import { RunsView } from "@/components/runs/runs-view";
import { SpendingNote } from "@/components/spending";
import { TopNav } from "@/components/top-nav";
import { ApiError, getRun, getSpending, listRuns } from "@/lib/api";
import { requireAuth } from "@/lib/auth";
import { apiSearch, parseQuery } from "@/lib/query";
import type { Run } from "@/lib/types";

async function loadOpenRun(id: string | null): Promise<{ run: Run | null; error: string | null }> {
  if (!id) return { run: null, error: null };
  try {
    return { run: await getRun(id), error: null };
  } catch (e) {
    if (e instanceof ApiError) return { run: null, error: e.status === 404 ? "Run not found." : e.message };
    throw e;
  }
}

export default async function Home({ searchParams }: PageProps<"/">) {
  const { name } = await requireAuth();
  const query = parseQuery(await searchParams);
  const [list, open, spending] = await Promise.all([listRuns(apiSearch(query)), loadOpenRun(query.run), getSpending()]);

  return (
    <div className="min-h-screen">
      <TopNav user={name} />
      <main className="mx-auto flex max-w-[1600px] flex-col gap-4 px-3 py-5 sm:px-6">
        <div>
          <h1 className="text-xl font-semibold text-fg">Runs</h1>
          <p className="text-sm text-muted">
            Agent runs of all users and{" "}
            <Link href="/triggers" className="text-accent hover:underline">
              triggers
            </Link>
            , newest first. Updates every few seconds.
          </p>
          <SpendingNote spending={spending} />
        </div>
        <AutoRefresh ms={3000} />
        <RunsView user={name} list={list} openRun={open.run} openError={open.error} />
      </main>
    </div>
  );
}
