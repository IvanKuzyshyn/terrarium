-- Only the gateway can ask GitHub anything, and the webhook listener must not reach it over the network. So the two talk
-- through these tables.

-- The listener asks whether someone can write to a repository, and deletes the row once it has the answer.
CREATE TABLE github_permission_checks (
  id        uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  repo      text NOT NULL,
  login     text NOT NULL,
  user_id   bigint NOT NULL,     -- a login can change hands
  asked_at  timestamptz NOT NULL DEFAULT now(),
  can_write boolean,             -- the answer, or
  problem   text                 -- why there is none
);

-- The result of each run that a mention started is posted as a comment once the run has ended.
CREATE TABLE github_replies (
  run_id          uuid PRIMARY KEY REFERENCES runs(id),
  issue           integer NOT NULL,            -- or pull request, in the run's repository
  status          text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','posted','failed')),
  attempts        integer NOT NULL DEFAULT 0,  -- counted before each, because one that was lost may have succeeded
  next_attempt_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX github_replies_pending ON github_replies (next_attempt_at) WHERE status = 'pending';
