CREATE TABLE server (
    id           TEXT PRIMARY KEY,
    name         TEXT NOT NULL,
    public_ip    TEXT,
    network_pool TEXT NOT NULL DEFAULT '10.213.0.0/16',
    api_port     INTEGER NOT NULL DEFAULT 7443,
    created_at   INTEGER NOT NULL
);

CREATE TABLE tokens (
    id           TEXT PRIMARY KEY,
    hash         TEXT NOT NULL UNIQUE,
    name         TEXT NOT NULL,
    kind         TEXT NOT NULL,
    role         TEXT NOT NULL,
    scopes       TEXT NOT NULL,
    selector     TEXT NOT NULL DEFAULT '*',
    expires_at   INTEGER,
    revoked_at   INTEGER,
    last_used_at INTEGER,
    created_at   INTEGER NOT NULL
);

CREATE TABLE apps (
    id         TEXT PRIMARY KEY,
    name       TEXT NOT NULL UNIQUE,
    created_at INTEGER NOT NULL
);

CREATE TABLE environments (
    id                 TEXT PRIMARY KEY,
    app_id             TEXT NOT NULL REFERENCES apps (id),
    name               TEXT NOT NULL,
    subnet             TEXT NOT NULL UNIQUE,
    current_release_id TEXT REFERENCES releases (id),
    active_op_id       TEXT REFERENCES operations (id),
    created_at         INTEGER NOT NULL,
    UNIQUE (app_id, name)
);

CREATE TABLE operations (
    id             TEXT PRIMARY KEY,
    kind           TEXT NOT NULL,
    env_id         TEXT REFERENCES environments (id),
    lock_key       TEXT,
    state          TEXT NOT NULL,
    steps          TEXT NOT NULL DEFAULT '[]',
    params         TEXT NOT NULL DEFAULT '{}',
    result         TEXT,
    error_code     TEXT,
    error_message  TEXT,
    actor_token_id TEXT,
    actor_name     TEXT,
    actor_kind     TEXT,
    release_id     TEXT,
    started_at     INTEGER NOT NULL,
    finished_at    INTEGER
);

CREATE UNIQUE INDEX operations_lock ON operations (lock_key)
    WHERE state = 'running' AND lock_key IS NOT NULL;
CREATE INDEX operations_env ON operations (env_id, started_at);

CREATE TABLE releases (
    id             TEXT PRIMARY KEY,
    env_id         TEXT NOT NULL REFERENCES environments (id),
    seq            INTEGER NOT NULL,
    state          TEXT NOT NULL,
    images         TEXT NOT NULL,
    config         TEXT NOT NULL,
    config_schema  INTEGER NOT NULL,
    git_sha        TEXT,
    source         TEXT NOT NULL,
    actor_token_id TEXT,
    actor_name     TEXT,
    actor_kind     TEXT,
    op_id          TEXT NOT NULL,
    image_retained INTEGER NOT NULL DEFAULT 1,
    created_at     INTEGER NOT NULL,
    UNIQUE (env_id, seq)
);

CREATE TABLE routes (
    host    TEXT PRIMARY KEY,
    env_id  TEXT NOT NULL REFERENCES environments (id),
    service TEXT NOT NULL,
    kind    TEXT NOT NULL
);
CREATE INDEX routes_env ON routes (env_id);
