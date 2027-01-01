-- Tokens used to be handed out for a name alone, so none of them may keep working. Existing users keep
-- their names and runs, but cannot log in until an admin gives them a password.
ALTER TABLE users
  DROP COLUMN token_hash,
  ADD COLUMN password_hash text,  -- null: cannot log in with a password
  ADD COLUMN is_admin      boolean NOT NULL DEFAULT false,
  ADD COLUMN disabled_at   timestamptz,
  -- Raised to end all of the user's web sessions.
  ADD COLUMN session_epoch integer NOT NULL DEFAULT 0;

-- Rows outlive the session: a browser that presents its last token is known to have logged in before.
CREATE TABLE web_sessions (
  token_hash  bytea PRIMARY KEY,
  user_name   text NOT NULL REFERENCES users(name) ON DELETE CASCADE,
  epoch       integer NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now(),
  expires_at  timestamptz NOT NULL
);

CREATE TABLE api_tokens (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  user_name     text NOT NULL REFERENCES users(name) ON DELETE CASCADE,
  name          text NOT NULL,
  token_hash    bytea NOT NULL UNIQUE,
  created_at    timestamptz NOT NULL DEFAULT now(),
  last_used_at  timestamptz,
  expires_at    timestamptz  -- null: never
);
CREATE INDEX api_tokens_user ON api_tokens (user_name, created_at);
