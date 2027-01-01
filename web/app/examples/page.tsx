import Link from "next/link";
import { Examples } from "@/components/examples";
import { TopNav } from "@/components/top-nav";
import { requireAuth } from "@/lib/auth";
import { TOUR_REPO } from "@/lib/examples";
import { PUBLIC_API_URL } from "@/lib/public-api";

export default async function ExamplesPage() {
  const { name } = await requireAuth();
  return (
    <div className="min-h-screen">
      <TopNav user={name} active="examples" />
      <main className="mx-auto flex max-w-3xl flex-col gap-5 px-3 py-5 sm:px-6">
        <div className="flex flex-col gap-1">
          <h1 className="text-xl font-semibold text-fg">Examples</h1>
          <p className="text-sm text-muted">
            Ready-to-run scenarios for trying Terrarium from a terminal. Pick the harness you have configured; each
            command starts a run, waits for the agent and prints the result. They need <code>curl</code> and{" "}
            <code>jq</code>, which macOS 15 and later include, and work in bash and zsh. Copy puts a real API
            token on the clipboard, which works for 24 hours and is listed under{" "}
            <Link href="/account" className="text-accent hover:underline">
              Account
            </Link>
            . The runs also appear under Runs.
          </p>
          <p className="text-sm text-muted">
            Examples that clone a repository need it on the operator&apos;s list: set{" "}
            <code className="break-all">TERRARIUM_GITHUB_REPOS={TOUR_REPO}</code> as step 4 of the README describes. Otherwise they print{" "}
            <code>Not started</code> with the reason.
          </p>
        </div>
        <Examples api={PUBLIC_API_URL} />
      </main>
    </div>
  );
}
