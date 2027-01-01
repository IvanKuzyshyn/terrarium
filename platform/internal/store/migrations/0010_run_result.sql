-- What the agent submitted (run.Result). Null if it submitted nothing, and for runs from before results.
ALTER TABLE runs ADD COLUMN result jsonb;
