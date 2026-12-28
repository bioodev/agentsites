-- Esquema de AgentSites. Aplicado con `IF NOT EXISTS`, así que es idempotente:
-- arrancar el servicio sobre una base existente no cambia nada.
--
-- Decisión A2: `deployments` y `events` referencian `sites` con ON DELETE SET NULL.
-- Al borrar un sitio se borran sus archivos del disco, pero el historial de
-- deploys y de eventos sobrevive con site_id = NULL. Por eso ambas tablas llevan
-- `slug` desnormalizado: sin él, el historial superviviente sería ilegible.

PRAGMA foreign_keys = ON;

CREATE TABLE IF NOT EXISTS sites (
  id            INTEGER PRIMARY KEY,
  slug          TEXT    NOT NULL UNIQUE,
  source_type   TEXT    NOT NULL,                    -- 'gitea' | 'upload'
  source_url    TEXT,                                -- URL de clonación (solo gitea)
  source_branch TEXT    NOT NULL DEFAULT 'main',
  subdir        TEXT    NOT NULL DEFAULT 'dist',
  max_versions  INTEGER NOT NULL DEFAULT 5,
  created_at    TEXT    NOT NULL,                    -- RFC3339
  created_by    TEXT    NOT NULL                     -- 'api' | 'webhook' | 'mcp'
);

-- La fila se identifica por el par (site_id, kind), no por site_id solo. Por eso
-- NO lleva `site_id INTEGER PRIMARY KEY`: combinado con el UNIQUE(site_id, kind),
-- SQLite rechaza el ON CONFLICT del upsert (verificado: "ON CONFLICT clause does
-- not match any PRIMARY KEY or UNIQUE constraint"). Con solo el UNIQUE funciona.
CREATE TABLE IF NOT EXISTS sites_secrets (
  site_id    INTEGER NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
  kind       TEXT    NOT NULL,                          -- 'webhook'
  secret     TEXT    NOT NULL,                          -- en claro a propósito (ver plan)
  created_at TEXT    NOT NULL,
  UNIQUE (site_id, kind)
);

CREATE TABLE IF NOT EXISTS deployments (
  id          INTEGER PRIMARY KEY,
  site_id     INTEGER REFERENCES sites(id) ON DELETE SET NULL,
  slug        TEXT    NOT NULL,                      -- desnormalizado: legible tras el borrado
  status      TEXT    NOT NULL,                      -- 'running'|'success'|'failed'|'cancelled'
  trigger     TEXT    NOT NULL,                      -- 'api'|'webhook'|'mcp'|'upload'
  commit_sha  TEXT,
  commit_url  TEXT,
  version     INTEGER,
  size_bytes  INTEGER,
  started_at  TEXT    NOT NULL,
  finished_at TEXT,
  duration_ms INTEGER,
  error       TEXT
);

CREATE TABLE IF NOT EXISTS versions (
  id         INTEGER PRIMARY KEY,
  site_id    INTEGER NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
  version    INTEGER NOT NULL,
  path       TEXT    NOT NULL,
  size_bytes INTEGER NOT NULL,
  commit_sha TEXT,
  created_at TEXT    NOT NULL,
  UNIQUE (site_id, version)
);

CREATE TABLE IF NOT EXISTS events (
  id           INTEGER PRIMARY KEY,
  site_id      INTEGER REFERENCES sites(id) ON DELETE SET NULL,
  slug         TEXT    NOT NULL,                     -- desnormalizado, igual que en deployments
  deployment_id INTEGER REFERENCES deployments(id) ON DELETE SET NULL,
  at           TEXT    NOT NULL,
  level        TEXT    NOT NULL,                     -- 'info'|'warn'|'error'
  message      TEXT    NOT NULL
);

-- Índices. Los dos últimos existen solo para el prune por antigüedad (A2).
CREATE INDEX IF NOT EXISTS idx_deploy_site ON deployments(site_id, id DESC);
CREATE INDEX IF NOT EXISTS idx_deploy_fin  ON deployments(finished_at);
CREATE INDEX IF NOT EXISTS idx_events_site ON events(site_id, id DESC);
CREATE INDEX IF NOT EXISTS idx_events_at   ON events(at);
CREATE INDEX IF NOT EXISTS idx_versions_site ON versions(site_id, version DESC);

-- Tokens de agente. Solo se guarda el SHA-256: el token se muestra una vez. El
-- índice parcial permite reusar un nombre después de revocarlo.
CREATE TABLE IF NOT EXISTS api_tokens (
  id         INTEGER PRIMARY KEY,
  name       TEXT NOT NULL,
  hash       BLOB NOT NULL,
  created_at TEXT NOT NULL,
  revoked_at TEXT
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_token_activo ON api_tokens(name) WHERE revoked_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_token_hash ON api_tokens(hash);
