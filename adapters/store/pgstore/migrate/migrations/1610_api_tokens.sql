-- Personal access tokens (core/apitoken): what an external MCP client authenticates with. Only the SHA-256 of the secret
-- is kept (hash); hint is its first characters, to recognise a token in a list. A revoked or expired token authenticates
-- nobody; rows stay so the person sees what was revoked.
CREATE TABLE IF NOT EXISTS work_api_tokens (
    id           text        PRIMARY KEY,
    login        text        NOT NULL REFERENCES work_users(login) ON DELETE CASCADE,
    name         text        NOT NULL,
    hash         text        NOT NULL UNIQUE,
    hint         text        NOT NULL DEFAULT '',
    created_at   timestamptz NOT NULL,
    last_used_at timestamptz,
    expires_at   timestamptz,
    revoked_at   timestamptz
);
CREATE INDEX IF NOT EXISTS work_api_tokens_login ON work_api_tokens (login, created_at DESC);
