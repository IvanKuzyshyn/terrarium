import "server-only";

import { createHash } from "node:crypto";
import { EncryptJWT, jwtDecrypt, type JWTPayload } from "jose";
import { cookies } from "next/headers";
import { redirect } from "next/navigation";

const COOKIE = "terrarium_session";
const MAX_AGE_S = 7 * 24 * 60 * 60; // as long as the API's session
// Outlives the session, and lets the API tell this browser's logins from those of strangers.
const PREVIOUS_COOKIE = "terrarium_previous_session";
const PREVIOUS_MAX_AGE_S = 90 * 24 * 60 * 60;
const DEV_SECRET = "terrarium-dev-only-secret-do-not-use-in-production";

export interface Auth {
  token: string; // of the session
  name: string;
  exampleToken?: string; // API token for the scripts of the Examples page, created when first copied
}

let key: Uint8Array | undefined;

function secretKey(): Uint8Array {
  if (key) return key;
  let secret = process.env.TERRARIUM_WEB_SECRET;
  if (!secret) {
    if (process.env.NODE_ENV === "production") {
      throw new Error("TERRARIUM_WEB_SECRET must be set in production");
    }
    secret = DEV_SECRET;
  }
  // A256GCM needs exactly 32 bytes; hashing accepts secrets of any length.
  key = new Uint8Array(createHash("sha256").update(secret).digest());
  return key;
}

// Secure cookies are not stored over plain http, so allow opting out for http-only setups
// (e.g. a phone reaching the host over a private overlay without TLS).
function secureCookie(): boolean {
  return process.env.NODE_ENV === "production" && process.env.TERRARIUM_INSECURE_COOKIE !== "1";
}

async function setCookie(name: string, payload: JWTPayload, maxAge: number): Promise<void> {
  const jwt = await new EncryptJWT(payload)
    .setProtectedHeader({ alg: "dir", enc: "A256GCM" })
    .setIssuedAt()
    .setExpirationTime(`${maxAge}s`)
    .encrypt(secretKey());
  (await cookies()).set(name, jwt, {
    httpOnly: true,
    sameSite: "lax",
    secure: secureCookie(),
    path: "/",
    maxAge,
  });
}

async function readCookie(name: string): Promise<JWTPayload | null> {
  const raw = (await cookies()).get(name)?.value;
  if (!raw) return null;
  try {
    return (await jwtDecrypt(raw, secretKey())).payload;
  } catch {
    return null;
  }
}

export async function setAuth(auth: Auth): Promise<void> {
  await setCookie(COOKIE, { ...auth }, MAX_AGE_S);
  await setCookie(PREVIOUS_COOKIE, { token: auth.token }, PREVIOUS_MAX_AGE_S);
}

export async function previousToken(): Promise<string | undefined> {
  const payload = await readCookie(PREVIOUS_COOKIE);
  return typeof payload?.token === "string" ? payload.token : undefined;
}

export async function clearAuth(): Promise<void> {
  (await cookies()).delete(COOKIE);
}

export async function getAuth(): Promise<Auth | null> {
  const payload = await readCookie(COOKIE);
  if (typeof payload?.token !== "string" || typeof payload.name !== "string") return null;
  const exampleToken = typeof payload.exampleToken === "string" ? payload.exampleToken : undefined;
  return { token: payload.token, name: payload.name, exampleToken };
}

export async function requireAuth(): Promise<Auth> {
  const auth = await getAuth();
  if (!auth) redirect("/login");
  return auth;
}
