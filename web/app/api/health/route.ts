import { API_URL } from "@/lib/api";

export const dynamic = "force-dynamic";

// Whether a page could be rendered now: this server answers and reaches the API.
export async function GET() {
  const ok = await fetch(`${API_URL}/healthz`, { cache: "no-store" }).then(
    (res) => res.ok,
    () => false,
  );
  return Response.json({ ok }, { status: ok ? 200 : 502 });
}
