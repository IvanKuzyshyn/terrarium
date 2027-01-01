# Terrarium web UI

Next.js (App Router, TypeScript) console for Terrarium runs. It is a backend-for-frontend over
the HTTP API in `docs/contracts/api.md`: the browser talks only to this app; server components,
server actions and the SSE proxy route call the API with the user's token, which lives in an
encrypted (`jose`, A256GCM), httpOnly, SameSite=Lax cookie. Login is by user name (`POST /login`,
localhost only); the browser gets the token only from `/api/token` when the user clicks a copy action.

- `/` lists all users' runs with a status filter and paging, and refreshes every 3 s. The view state is
  in the query string; `?run=<id>` opens a run in a right-side drawer. The owner can cancel it there.
- The drawer follows the run's events through `/api/runs/<id>/events`. After a dropped connection it
  resumes from the last event id. The result comes with the run. The final message, pushed branches and
  blocked requests are read from these events (`lib/events.ts`), because the run does not contain them.
- `/new` starts a run. Each form sends one `Idempotency-Key`, also when it is submitted again, so a double
  click or a retry does not start a second run.
- `/examples` has scripts that use the API directly.

Everything that comes from a run, its result included, is untrusted and rendered as text, never as HTML or
Markdown. Links go only to github.com and are
built from the repository, branch and pull request number.

## Environment

| Variable | Default | Purpose |
|---|---|---|
| `TERRARIUM_API_URL` | `http://127.0.0.1:8080` | Base URL of the Terrarium API (server-side only) |
| `TERRARIUM_WEB_SECRET` | dev-only fallback | Cookie encryption secret. Required in production: the server exits at startup without it. Use a long random value (`openssl rand -base64 32`) |
| `TERRARIUM_INSECURE_COOKIE` | unset | Set to `1` to drop the `Secure` cookie flag in production when serving over plain http from a host other than `localhost` |
| `PORT` | `3000` | Listen port |

## Development against the mock API

The mock (`mock/server.mjs`, no dependencies) implements the API contract in memory, including SSE,
and simulates runs with Claude- and Codex-shaped events and a blocked request. Log in with any user
name; `dev` and `mallory` have 70 finished runs and 2 live ones. A prompt with the word `slow` makes a
longer run, one with `fail` a failed run, one with `ask` a run that needs input, one with `unsafe` a run marked as using the unsafe runtime.

```sh
npm install
npm run mock                                   # API mock on :8081
TERRARIUM_API_URL=http://127.0.0.1:8081 npm run dev   # UI on :3000
```

`MOCK_PORT` and `MOCK_STEP_MS` (delay between simulated events) tune the mock. `MOCK_DROP_AFTER=4` cuts
every event stream after 4 events, to test resuming.

## Checks

```sh
npm run lint
npm run typecheck    # next typegen && tsc --noEmit (route types are generated)
npm run build
```

## Production

```sh
npm run build
TERRARIUM_API_URL=http://127.0.0.1:8080 TERRARIUM_WEB_SECRET=... node .next/standalone/server.js
```

(`next start` also works but warns because the build uses `output: "standalone"`; copy
`.next/static` next to the standalone server if you run it outside the Docker image.)

Docker (multi-stage, standalone output, runs as the non-root `node` user):

```sh
docker build -t terrarium-web:local web
docker run --rm -p 3000:3000 \
  -e TERRARIUM_API_URL=http://host.docker.internal:8080 \
  -e TERRARIUM_WEB_SECRET=... terrarium-web:local
```

Bind to localhost. Login has no password and the API serves it only for allowed hosts
(`TERRARIUM_LOGIN_ALLOWED_HOSTS`, default `localhost`); never publish it on a public interface.
