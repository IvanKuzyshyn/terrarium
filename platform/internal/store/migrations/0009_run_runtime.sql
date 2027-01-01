-- The container runtime the run's sandbox was created with. Null without a sandbox, and for earlier
-- runs, which ran on whatever Docker's default was.
ALTER TABLE runs ADD COLUMN runtime text;
