-- A follow-up continues an earlier run. The API sets the first three when it creates the run, the worker the
-- rest when it has prepared the sandbox.
ALTER TABLE runs
  ADD COLUMN follow_up_of     uuid REFERENCES runs(id),
  ADD COLUMN start_clean      boolean NOT NULL DEFAULT false,  -- do not use the earlier run's snapshot
  ADD COLUMN branch           text,         -- the only branch outside its own prefix that the run may push to
  ADD COLUMN inherited        text CHECK (inherited IN ('conversation','workspace','result')),
  ADD COLUMN inherited_reason text;         -- why it is less than could be expected
CREATE INDEX runs_follow_up_of ON runs (follow_up_of) WHERE follow_up_of IS NOT NULL;
