-- Runs replaced sessions, and local data is not carried over. Runs created before they could be
-- executed are dropped too: otherwise the worker would start all of them after the upgrade.
DROP TABLE session_events, turns, sessions;
DELETE FROM runs;

ALTER TABLE runs
  ADD COLUMN gateway_secret_hash bytea UNIQUE,                     -- set when the run starts
  ADD COLUMN stdout_offset       bigint NOT NULL DEFAULT 0,        -- agent output already in run_events
  ADD COLUMN stderr_offset       bigint NOT NULL DEFAULT 0,
  ADD COLUMN tokens_used         bigint NOT NULL DEFAULT 0,
  ADD COLUMN cost_usd            numeric(14, 6) NOT NULL DEFAULT 0, -- estimate from list prices
  ADD COLUMN cost_complete       boolean NOT NULL DEFAULT true;    -- false once a model had no price
