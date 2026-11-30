CREATE TABLE local_credentials (
    ref TEXT PRIMARY KEY,
    envelope BLOB NOT NULL CHECK (length(envelope) >= 29),
    legacy_removed INTEGER NOT NULL DEFAULT 0 CHECK (legacy_removed IN (0, 1))
);
