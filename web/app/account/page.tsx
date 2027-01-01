import { TopNav } from "@/components/top-nav";
import { listTokens } from "@/lib/api";
import { requireAuth } from "@/lib/auth";
import { PUBLIC_API_URL } from "@/lib/public-api";
import { PasswordForm } from "./password-form";
import { Tokens } from "./tokens";

export default async function AccountPage() {
  const { name } = await requireAuth();
  const tokens = await listTokens();
  return (
    <div className="min-h-screen">
      <TopNav user={name} active="account" />
      <main className="mx-auto flex max-w-3xl flex-col gap-8 px-3 py-5 sm:px-6">
        <h1 className="text-xl font-semibold text-fg">Account</h1>
        <section className="flex flex-col gap-3">
          <div className="flex flex-col gap-1">
            <h2 className="text-base font-semibold text-fg">API tokens</h2>
            <p className="text-sm text-muted">
              For the HTTP API and for MCP clients. A token starts and cancels runs as you, until you revoke it.
            </p>
          </div>
          <Tokens tokens={tokens} api={PUBLIC_API_URL} />
        </section>
        <section className="flex flex-col gap-3">
          <div className="flex flex-col gap-1">
            <h2 className="text-base font-semibold text-fg">Password</h2>
            <p className="text-sm text-muted">
              At least 15 characters. A change ends all your sessions, this one included. API tokens keep working.
            </p>
          </div>
          <PasswordForm />
        </section>
      </main>
    </div>
  );
}
