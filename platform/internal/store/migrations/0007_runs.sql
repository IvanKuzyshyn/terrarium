-- A run is one request with a spec frozen at creation and at most one outcome.
CREATE TABLE runs (
  id                   uuid PRIMARY KEY,
  owner                text NOT NULL,
  name                 text NOT NULL,
  prompt               text NOT NULL,
  spec                 jsonb NOT NULL,
  status               text NOT NULL DEFAULT 'queued' CHECK (status IN
                         ('queued','running','succeeded','failed','needs_input','cancelled')),
  cancel_requested_at  timestamptz,  -- set when a running run is asked to stop
  error                text,
  idempotency_key      text,
  request_hash         bytea NOT NULL,  -- tells a retry from a different request with the same key
  created_at           timestamptz NOT NULL DEFAULT now(),
  started_at           timestamptz,
  ended_at             timestamptz,
  UNIQUE (owner, idempotency_key)
);
CREATE INDEX runs_created ON runs (created_at DESC, id DESC);

-- The id is the stream cursor. Appends lock the run first, so a run's ids become visible in order.
CREATE TABLE run_events (
  id       bigserial PRIMARY KEY,
  run_id   uuid NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  kind     text NOT NULL CHECK (kind IN ('lifecycle','harness','stderr','egress','system')),
  payload  jsonb NOT NULL,
  ts       timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX run_events_run_id ON run_events (run_id, id);
