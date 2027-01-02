-- For the runs that triggers start; null for those of users.
ALTER TABLE runs
  ADD COLUMN event         text,            -- what the agent gets as a file. Not jsonb, which refuses some valid JSON
  ADD COLUMN daily_cap_usd numeric(14, 6);  -- of the run's trigger when the run was created

-- Why each event did or did not start a run. It must not hold anything else that a sender wrote.
CREATE TABLE trigger_deliveries (
  id          bigserial PRIMARY KEY,
  trigger     text NOT NULL,
  event_id    text NOT NULL,  -- '' if the event had none that could be used
  outcome     text NOT NULL CHECK (outcome IN ('started','duplicate','filtered','over_cap','refused')),
  reason      text NOT NULL,  -- '' if it started a run
  run_id      uuid REFERENCES runs(id),  -- the run it started, or the one that the same event had started before
  created_at  timestamptz NOT NULL DEFAULT now(),
  CHECK ((run_id IS NOT NULL) = (outcome IN ('started','duplicate')))
);
CREATE INDEX trigger_deliveries_trigger ON trigger_deliveries (trigger, id);
