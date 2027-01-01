"use client";

import { useActionState } from "react";
import { createToken, revokeToken } from "@/app/actions";
import { CopyBlock } from "@/components/copy-block";
import { RelTime } from "@/components/rel-time";
import type { ApiToken } from "@/lib/types";

export function Tokens({ tokens, api }: { tokens: ApiToken[]; api: string }) {
  const [state, action, pending] = useActionState(createToken, {});
  return (
    <>
      <form action={action} className="flex flex-wrap gap-2">
        <input
          name="name"
          aria-label="Name of the new token"
          placeholder="Name, e.g. laptop"
          autoComplete="off"
          required
          maxLength={100}
          className="min-w-0 flex-1 rounded border border-line bg-panel px-3 py-2 text-sm text-fg outline-none focus:border-accent"
        />
        <button
          disabled={pending}
          className="rounded bg-accent px-3 py-2 text-sm font-medium text-black disabled:opacity-50"
        >
          {pending ? "Creating…" : "Create token"}
        </button>
      </form>
      {state.error && (
        <p role="alert" className="text-sm text-red-400">
          {state.error}
        </p>
      )}
      {state.token && (
        <div role="status" className="flex flex-col gap-2 rounded-md border border-amber-500/40 bg-amber-500/10 p-3">
          <p className="text-sm text-amber-200">Copy the token now. It is not shown again.</p>
          <CopyBlock label="token" text={state.token} />
          <p className="text-sm text-muted">Or add Terrarium to Claude Code as an MCP server:</p>
          <CopyBlock
            label="Claude Code command"
            text={`claude mcp add --transport http --scope user terrarium ${api}/mcp --header "Authorization: Bearer ${state.token}"`}
          />
        </div>
      )}
      {tokens.length === 0 ? (
        <p className="text-sm text-muted">You have no tokens.</p>
      ) : (
        <ul className="divide-y divide-line rounded-md border border-line bg-panel">
          {tokens.map((t) => (
            <Token key={t.id} token={t} />
          ))}
        </ul>
      )}
    </>
  );
}

function Token({ token }: { token: ApiToken }) {
  const [state, action, pending] = useActionState(revokeToken, {});
  return (
    <li className="flex items-center gap-3 px-3 py-2.5">
      <div className="min-w-0 flex-1">
        <p className="text-sm break-words text-fg">{token.name}</p>
        <p className="text-xs text-muted">
          Created <RelTime iso={token.created_at} /> ·{" "}
          {token.last_used_at ? (
            <>
              last used <RelTime iso={token.last_used_at} />
            </>
          ) : (
            "never used"
          )}
          {token.expires_at && (
            <>
              {" "}
              · expires <RelTime iso={token.expires_at} />
            </>
          )}
        </p>
        {state.error && (
          <p role="alert" className="text-xs text-red-400">
            {state.error}
          </p>
        )}
      </div>
      <form action={action}>
        <input type="hidden" name="id" value={token.id} />
        <button
          disabled={pending}
          aria-label={`Revoke ${token.name}`}
          className="rounded-md border border-line px-2.5 py-1 text-sm text-red-400 hover:border-red-400 disabled:opacity-50"
        >
          {pending ? "Revoking…" : "Revoke"}
        </button>
      </form>
    </li>
  );
}
