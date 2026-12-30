-- One row per session the gateway started. Usage is never stored as a total:
-- what a visitor has left is summed from the rows of the last 24 hours, so it
-- comes back by itself as they age out.
CREATE TABLE IF NOT EXISTS sessions (
  id          TEXT PRIMARY KEY,           -- ours, made before the session exists
  session_id  TEXT UNIQUE,                -- Voqalize's, once sessions.connect answers
  visitor     TEXT NOT NULL,              -- keyed hash of the network address
  created_at  INTEGER NOT NULL,           -- unix seconds
  granted     INTEGER NOT NULL,           -- seconds this session may run
  diagrams_granted INTEGER NOT NULL,
  started_at  INTEGER,                    -- the brain picked up
  ended_at    INTEGER,
  seconds     INTEGER NOT NULL DEFAULT 0, -- as the brain reported at the end
  diagrams    INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS sessions_visitor ON sessions (visitor, created_at);
CREATE INDEX IF NOT EXISTS sessions_created ON sessions (created_at);
