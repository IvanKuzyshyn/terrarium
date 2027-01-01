-- What is left of a run's workspace. Null until the run has ended, and for runs that ended before there
-- were snapshots. The object in the bucket is named after the run and the checksum.
ALTER TABLE runs
  ADD COLUMN snapshot_status     text CHECK (snapshot_status IN ('pending','available','missing','expired')),
  ADD COLUMN snapshot_reason     text,         -- why it is missing
  ADD COLUMN snapshot_bytes      bigint,       -- compressed
  ADD COLUMN snapshot_sha256     bytea,
  ADD COLUMN snapshot_expires_at timestamptz;
CREATE INDEX runs_snapshot ON runs (snapshot_status) WHERE snapshot_status IN ('pending','available');
