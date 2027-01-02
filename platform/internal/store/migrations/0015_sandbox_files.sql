-- Presets are called sandboxes now.
UPDATE runs SET spec = (spec - 'preset') || jsonb_build_object('sandbox', spec->'preset') WHERE spec ? 'preset';
-- How far the worker has collected the output of the setup commands.
ALTER TABLE runs
  ADD COLUMN setup_command       integer NOT NULL DEFAULT 0,  -- the one started last, from 1
  ADD COLUMN setup_stdout_offset bigint  NOT NULL DEFAULT 0,
  ADD COLUMN setup_stderr_offset bigint  NOT NULL DEFAULT 0;
