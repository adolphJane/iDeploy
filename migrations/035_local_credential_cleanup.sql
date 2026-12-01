ALTER TABLE local_credentials ADD COLUMN legacy_removed INTEGER NOT NULL DEFAULT 0 CHECK (legacy_removed IN (0, 1));
