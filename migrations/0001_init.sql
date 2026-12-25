CREATE TABLE config_keys (
  id             BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  env            TEXT NOT NULL,
  key            TEXT NOT NULL,
  definition     JSONB NOT NULL,
  selector       JSONB NOT NULL,          -- copy of definition.selector, for label matching
  stable_version BIGINT,
  frozen_reason  TEXT,
  outcomes       TEXT NOT NULL DEFAULT '', -- last finished rollouts, oldest first: S or F
  UNIQUE (env, key)
);

CREATE TABLE versions (
  id           BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  key_id       BIGINT NOT NULL REFERENCES config_keys(id),
  digest       TEXT NOT NULL,
  size_bytes   BIGINT NOT NULL,
  signature    BYTEA NOT NULL,
  published_by TEXT NOT NULL,
  quarantined  BOOLEAN NOT NULL DEFAULT false,
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (key_id, digest)
);

ALTER TABLE config_keys ADD FOREIGN KEY (stable_version) REFERENCES versions(id);

CREATE TABLE instances (
  id           TEXT PRIMARY KEY,
  env          TEXT NOT NULL,
  labels       JSONB NOT NULL,
  last_seen_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX instances_env ON instances (env);

CREATE TABLE rollouts (
  id               BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  key_id           BIGINT NOT NULL REFERENCES config_keys(id),
  from_version     BIGINT NOT NULL REFERENCES versions(id),
  to_version       BIGINT NOT NULL REFERENCES versions(id),
  state            TEXT NOT NULL,
  state_version    BIGINT NOT NULL DEFAULT 0,
  profile          TEXT NOT NULL DEFAULT '',
  risk             JSONB,
  waves            INT NOT NULL DEFAULT 0,
  current_wave     INT NOT NULL DEFAULT 0,
  wave_phase       TEXT NOT NULL DEFAULT '',
  phase_started    TIMESTAMPTZ NOT NULL DEFAULT now(),
  bake_ms          BIGINT NOT NULL DEFAULT 0,
  extended         BOOLEAN NOT NULL DEFAULT false,
  fail_streak      INT NOT NULL DEFAULT 0,
  reason           TEXT NOT NULL DEFAULT '',
  change_size      INT NOT NULL DEFAULT 0,
  published_by     TEXT NOT NULL,
  emergency_reason TEXT NOT NULL DEFAULT '',
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  started_at       TIMESTAMPTZ,            -- first wave released
  finished_at      TIMESTAMPTZ
);
CREATE INDEX rollouts_key ON rollouts (key_id, id DESC);

-- Rule 1: one active rollout per key, enforced by the database.
CREATE UNIQUE INDEX one_active_rollout ON rollouts (key_id)
  WHERE state IN ('VALIDATING','AWAITING_APPROVAL','RUNNING','PAUSED','ROLLING_BACK');

-- One waiting version per key.
CREATE UNIQUE INDEX one_pending_rollout ON rollouts (key_id) WHERE state = 'PENDING';

CREATE TABLE rollout_targets (
  rollout_id  BIGINT NOT NULL REFERENCES rollouts(id),
  instance_id TEXT NOT NULL REFERENCES instances(id),
  stratum     TEXT NOT NULL,
  wave        INT NOT NULL,
  status      TEXT NOT NULL,   -- WAITING, ASSIGNED, APPLIED, REVERTED, ROLLED_BACK, LOST
  reason      TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (rollout_id, instance_id)
);

CREATE TABLE assignments (
  instance_id TEXT NOT NULL REFERENCES instances(id),
  key_id      BIGINT NOT NULL REFERENCES config_keys(id),
  version_id  BIGINT NOT NULL REFERENCES versions(id),
  generation  BIGINT NOT NULL,
  rollout_id  BIGINT NOT NULL DEFAULT 0,  -- 0: plain convergence to stable
  PRIMARY KEY (instance_id, key_id)
);
CREATE INDEX assignments_key ON assignments (key_id);

-- Append-only: every transition, judge decision and human action.
CREATE TABLE events (
  id         BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  key_id     BIGINT REFERENCES config_keys(id),
  rollout_id BIGINT REFERENCES rollouts(id),
  actor      TEXT NOT NULL,
  kind       TEXT NOT NULL,
  data       JSONB NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX events_rollout ON events (rollout_id, id);
CREATE INDEX events_key ON events (key_id, id);

CREATE TABLE leases (
  name       TEXT PRIMARY KEY,
  holder     TEXT NOT NULL,
  expires_at TIMESTAMPTZ NOT NULL
);

CREATE TABLE api_tokens (
  token_hash BYTEA PRIMARY KEY,           -- SHA-256 of a random 256-bit token
  name       TEXT NOT NULL UNIQUE,
  role       TEXT NOT NULL CHECK (role IN ('viewer','publisher','approver')),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
