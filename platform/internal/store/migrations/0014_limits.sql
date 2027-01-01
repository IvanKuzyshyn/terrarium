-- For the queue and the money spent today, which are computed again every time a run may start.
CREATE INDEX runs_active ON runs (status, created_at, id) WHERE status IN ('queued','running');
CREATE INDEX runs_started ON runs (started_at);
