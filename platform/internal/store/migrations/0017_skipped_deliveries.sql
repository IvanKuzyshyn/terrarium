-- A schedule's time that came while an earlier run of the trigger was queued or running.
ALTER TABLE trigger_deliveries
  DROP CONSTRAINT trigger_deliveries_outcome_check,
  ADD CONSTRAINT trigger_deliveries_outcome_check CHECK (outcome IN ('started','duplicate','filtered','over_cap','refused','skipped'));
