import { apiRaw, createToken } from "@/lib/api";
import { getAuth, setAuth } from "@/lib/auth";

export const dynamic = "force-dynamic";

const LIFETIME_HOURS = 24;

// Hands an API token for the Examples page to the browser when the user copies a script; pages never
// embed one. The API shows a token only once, so the session cookie keeps it for the next copy.
export async function POST(req: Request) {
  // SameSite=Lax lets pages on other ports of this host through. Server actions check this themselves.
  const origin = req.headers.get("origin");
  if (!origin || new URL(origin).host !== req.headers.get("host")) return Response.json({ error: "forbidden" }, { status: 403 });
  const auth = await getAuth();
  if (!auth) return Response.json({ error: "unauthorized" }, { status: 401 });

  let token = auth.exampleToken;
  // It may have expired or been revoked.
  if (!token || !(await apiRaw(token, "/whoami")).ok) {
    token = (await createToken("Examples page", LIFETIME_HOURS)).token;
    await setAuth({ ...auth, exampleToken: token });
  }
  return Response.json({ token }, { headers: { "Cache-Control": "no-store" } });
}
