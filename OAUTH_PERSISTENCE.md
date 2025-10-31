# OAuth & YouTube Multi-Account Persistence

This service supports storing multiple YouTube OAuth connections per user so that, after logging in with Google, each user can activate one of their connected YouTube accounts and fetch videos using that account's access token.

## Storage Backends

Default order of preference at startup:

1. PostgreSQL (if a Postgres connection `psqlDb` is initialized) – table `youtube_accounts`.
2. Microsoft SQL Server (if `mysqlDb` variable points to an MSSQL instance) – table `dbo.youtube_accounts`.
3. In-memory fallback (non-persistent; accounts disappear on service restart).

To force MSSQL even when Postgres is also available set:

```
YOUTUBE_ACCOUNTS_PREFER_MSSQL=true
```

Behavior with the flag:

1. Try MSSQL. If schema ensure succeeds, use it.
2. If MSSQL unavailable or schema ensure fails, fall back to Postgres (if present).
3. Else fallback to in-memory.

If neither Postgres nor MSSQL is available, the in-memory repository is used and you'll lose accounts after restart (symptom: list returns empty after refresh/redeploy).

## PostgreSQL Schema

```sql
CREATE TABLE IF NOT EXISTS youtube_accounts (
  user_id TEXT NOT NULL,
  account_id UUID NOT NULL,
  channel_id TEXT NULL,
  channel_title TEXT NULL,
  access_token TEXT NOT NULL,
  refresh_token TEXT NOT NULL,
  token_expiry TIMESTAMPTZ NULL,
  scopes JSONB NULL,
  is_active BOOLEAN NOT NULL DEFAULT FALSE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS ix_youtube_accounts_user ON youtube_accounts(user_id);
CREATE UNIQUE INDEX IF NOT EXISTS ux_youtube_accounts_user_active ON youtube_accounts(user_id) WHERE is_active = TRUE;
```

## MSSQL Schema (Ensured Automatically)

```sql
CREATE TABLE dbo.youtube_accounts (
  user_id NVARCHAR(128) NOT NULL,
  account_id UNIQUEIDENTIFIER NOT NULL,
  channel_id NVARCHAR(128) NULL,
  channel_title NVARCHAR(512) NULL,
  access_token NVARCHAR(MAX) NOT NULL,
  refresh_token NVARCHAR(MAX) NOT NULL,
  token_expiry DATETIMEOFFSET NULL,
  scopes NVARCHAR(MAX) NULL,
  is_active BIT NOT NULL DEFAULT 0,
  created_at DATETIMEOFFSET NOT NULL DEFAULT SYSUTCDATETIME(),
  updated_at DATETIMEOFFSET NOT NULL DEFAULT SYSUTCDATETIME()
);
CREATE INDEX IX_youtube_accounts_user ON dbo.youtube_accounts(user_id);
CREATE UNIQUE INDEX UX_youtube_accounts_user_active ON dbo.youtube_accounts(user_id) WHERE is_active=1;
```

## Activation Semantics

Only one account per user can have `is_active = TRUE`. Activation endpoint:

POST `/api/youtube/accounts/:accountId/activate`

This flips any previously active account to inactive atomically.

## OAuth Auto-Provisioning

During Google OAuth callback, if YouTube capabilities (`youtube_read` / `youtube_upload`) are granted, the service will:

1. Discover or refresh user identity.
2. Look for an active YouTube account for the user.
3. Create a new account (and mark active) if none exists; otherwise update the existing active one.

## Fetching Videos

Endpoint: `GET /api/youtube/videos/active`

This clones a YouTube API client using the active account's stored tokens and (if necessary) persists refreshed tokens and channel metadata.

## Troubleshooting Persistence

| Symptom | Likely Cause | Fix |
| ------- | ------------ | --- |
| Accounts disappear after server restart | In-memory repo in use | Provide Postgres or MSSQL connection env vars |
| Activation fails with 500 | Missing table / migration failure | Check logs for `failed ensuring youtube accounts schema` |
| Always empty list | Different DB used than expected | Verify logs for which repository initialized |

## Logs to Watch

- `YouTubeAccountRepositoryPostgres initialized` or `YouTubeAccountRepositoryMSSQL initialized`
- `Using in-memory YouTubeAccount repository` (warning for persistence)
- `oauth_youtube_account_created` / `oauth_youtube_account_updated`

## Security Notes

Access & refresh tokens are stored in plaintext currently. Roadmap items:

- Optional encryption at rest (KMS / Vault key).
- Token masking in list responses (already partially implemented when mapping outputs).

## Next Steps

If you need cross-environment migrations, integrate a migration tool (e.g., golang-migrate) instead of the simple ensure functions.
