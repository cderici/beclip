CREATE TABLE users (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  webauthn_handle BLOB NOT NULL UNIQUE
);

CREATE TABLE passkeys (
  id BLOB PRIMARY KEY,
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  credential BLOB NOT NULL,
  label TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  last_used_at INTEGER
);
CREATE INDEX passkeys_user ON passkeys(user_id);

CREATE TABLE sessions (
  id BLOB PRIMARY KEY,
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  passkey_id BLOB NOT NULL REFERENCES passkeys(id) ON DELETE CASCADE,
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL,
  user_agent TEXT NOT NULL
);
CREATE INDEX sessions_passkey ON sessions(passkey_id);
CREATE INDEX sessions_expires ON sessions(expires_at);

CREATE TABLE enrollments (
  id BLOB PRIMARY KEY,
  user_id INTEGER REFERENCES users(id) ON DELETE CASCADE,
  user_name TEXT,
  webauthn_handle BLOB,
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL,
  used_at INTEGER,
  CHECK ((user_id IS NULL) = (webauthn_handle IS NOT NULL))
);
CREATE INDEX enrollments_expires ON enrollments(expires_at);

CREATE TABLE items (
  id TEXT PRIMARY KEY,
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  kind TEXT NOT NULL CHECK (kind IN ('text', 'image', 'file')),
  mime TEXT NOT NULL,
  size INTEGER NOT NULL,
  content_mac BLOB NOT NULL,
  content BLOB NOT NULL,
  source TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  pinned INTEGER NOT NULL DEFAULT 0,
  sensitive INTEGER NOT NULL DEFAULT 0,
  expires_at INTEGER
);
CREATE UNIQUE INDEX items_user_mac ON items(user_id, content_mac);
CREATE INDEX items_user_id ON items(user_id, id);
CREATE INDEX items_expires ON items(expires_at) WHERE expires_at IS NOT NULL;

CREATE TABLE audit_log (
  ts INTEGER NOT NULL,
  user_id INTEGER,
  event TEXT NOT NULL,
  ip TEXT NOT NULL
);
CREATE INDEX audit_log_ts ON audit_log(ts);
