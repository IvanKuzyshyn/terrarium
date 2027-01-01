import { redirect } from "next/navigation";
import { apiRaw } from "@/lib/api";
import { getAuth } from "@/lib/auth";

export const dynamic = "force-dynamic";

// The API's headers that make the browser save the file instead of showing it. Next.js would drop Content-Length;
// a download that breaks off fails in the browser without it, too.
const PASSED_ON = ["Content-Type", "Content-Disposition", "X-Content-Type-Options", "Cache-Control"];

// Passes a snapshot on, so that the browser never holds the API token.
export async function GET(req: Request, ctx: RouteContext<"/api/runs/[id]/snapshot">) {
  const auth = await getAuth();
  if (!auth) redirect("/login");

  const { id } = await ctx.params;
  let upstream: Response;
  try {
    upstream = await apiRaw(auth.token, `/runs/${encodeURIComponent(id)}/snapshot`, { signal: req.signal });
  } catch {
    return Response.json({ error: "API unreachable" }, { status: 502 });
  }
  if (upstream.status === 401) redirect("/login?expired=1");
  const headers = new Headers();
  for (const name of PASSED_ON) {
    const value = upstream.headers.get(name);
    if (value) headers.set(name, value);
  }
  return new Response(upstream.body, { status: upstream.status, headers });
}
