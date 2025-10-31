package persistence

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"my-project/domain/oauth"
)

// EnsureUserIdentitiesSchema creates the user_identities table (PostgreSQL variant)
func EnsureUserIdentitiesSchema(db *sql.DB) error {
	// We need to determine an existing users table to reference, if any.
	// Accept either plural 'users' or singular 'user'. If neither exists, create table without FK.
	var usersTable string
	probe := `SELECT table_name FROM information_schema.tables WHERE table_schema='public' AND table_name IN ('users','user') ORDER BY CASE table_name WHEN 'users' THEN 1 ELSE 2 END LIMIT 1`
	if err := db.QueryRow(probe).Scan(&usersTable); err != nil && err != sql.ErrNoRows {
		return fmt.Errorf("probe users table: %w", err)
	}
	fkClause := ""
	if usersTable != "" { // found a table to reference
		fkClause = fmt.Sprintf("REFERENCES public.%s(id) ON DELETE CASCADE", usersTable)
	}
	ddl := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS user_identities (
  id BIGSERIAL PRIMARY KEY,
  user_id BIGINT NOT NULL %s,
  provider VARCHAR(50) NOT NULL,
  provider_user_id VARCHAR(190) NOT NULL,
  email VARCHAR(190),
  username VARCHAR(190),
  display_name VARCHAR(190),
  avatar_url TEXT,
  raw_profile JSONB,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  UNIQUE(provider, provider_user_id),
  UNIQUE(provider, user_id)
)`, fkClause)
	if _, err := db.Exec(ddl); err != nil {
		return fmt.Errorf("create user_identities: %w", err)
	}
	return nil
}

// EnsureUserIdentitiesColumns guarantees newer columns exist even if an older fallback DDL created a minimal table.
// This addresses runtime errors like: column "username" of relation "user_identities" does not exist
// which can appear when the initial fallback creation (older code) omitted these fields.
func EnsureUserIdentitiesColumns(db *sql.DB) error {
	// Attempt silent rename if legacy column name 'raw' exists instead of 'raw_profile'.
	// Ignore error (either because raw doesn't exist or rename already performed).
	_, _ = db.Exec(`DO $$ BEGIN
	IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name='user_identities' AND column_name='raw') AND
	   NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name='user_identities' AND column_name='raw_profile') THEN
		ALTER TABLE user_identities RENAME COLUMN raw TO raw_profile;
	END IF; END $$;`)

	stmts := []string{
		`ALTER TABLE user_identities ADD COLUMN IF NOT EXISTS username VARCHAR(190)`,
		`ALTER TABLE user_identities ADD COLUMN IF NOT EXISTS display_name VARCHAR(190)`,
		`ALTER TABLE user_identities ADD COLUMN IF NOT EXISTS avatar_url TEXT`,
		`ALTER TABLE user_identities ADD COLUMN IF NOT EXISTS raw_profile JSONB`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return fmt.Errorf("ensure user_identities column with statement '%s': %w", s, err)
		}
	}
	return nil
}

type postgresIdentityRepository struct{ db *sql.DB }

func NewPostgresIdentityRepository(db *sql.DB) *postgresIdentityRepository {
	return &postgresIdentityRepository{db: db}
}

func (r *postgresIdentityRepository) Upsert(identity *oauth.UserIdentity) error {
	now := time.Now().UTC()
	if identity.CreatedAt.IsZero() {
		identity.CreatedAt = now
	}
	identity.UpdatedAt = now
	q := `INSERT INTO user_identities (user_id, provider, provider_user_id, email, username, display_name, avatar_url, raw_profile, created_at, updated_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
ON CONFLICT (provider, provider_user_id) DO UPDATE SET
  email=EXCLUDED.email,
  username=EXCLUDED.username,
  display_name=EXCLUDED.display_name,
  avatar_url=EXCLUDED.avatar_url,
  raw_profile=EXCLUDED.raw_profile,
  updated_at=EXCLUDED.updated_at`
	_, err := r.db.Exec(q, identity.UserID, identity.Provider, identity.ProviderUserID, identity.Email, identity.Username, identity.DisplayName, identity.AvatarURL, identity.RawProfile, identity.CreatedAt, identity.UpdatedAt)
	return err
}

func (r *postgresIdentityRepository) FindByProviderUser(provider, providerUserID string) (*oauth.UserIdentity, error) {
	row := r.db.QueryRow(`SELECT id, user_id, provider, provider_user_id, email, username, display_name, avatar_url, raw_profile, created_at, updated_at FROM user_identities WHERE provider=$1 AND provider_user_id=$2`, provider, providerUserID)
	return scanIdentity(row)
}

func (r *postgresIdentityRepository) FindByUserAndProvider(userID int64, provider string) (*oauth.UserIdentity, error) {
	row := r.db.QueryRow(`SELECT id, user_id, provider, provider_user_id, email, username, display_name, avatar_url, raw_profile, created_at, updated_at FROM user_identities WHERE user_id=$1 AND provider=$2`, userID, provider)
	return scanIdentity(row)
}

func (r *postgresIdentityRepository) ListByUser(userID int64) ([]oauth.UserIdentity, error) {
	rows, err := r.db.Query(`SELECT id, user_id, provider, provider_user_id, email, username, display_name, avatar_url, raw_profile, created_at, updated_at FROM user_identities WHERE user_id=$1 ORDER BY provider`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []oauth.UserIdentity
	for rows.Next() {
		var id oauth.UserIdentity
		if err := rows.Scan(&id.ID, &id.UserID, &id.Provider, &id.ProviderUserID, &id.Email, &id.Username, &id.DisplayName, &id.AvatarURL, &id.RawProfile, &id.CreatedAt, &id.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (r *postgresIdentityRepository) FindUserIDByEmail(email string) (*int64, error) {
	row := r.db.QueryRow(`SELECT user_id FROM user_identities WHERE LOWER(email)=LOWER($1) LIMIT 1`, email)
	var uid int64
	if err := row.Scan(&uid); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &uid, nil
}

func (r *postgresIdentityRepository) Delete(userID int64, provider string) error {
	_, err := r.db.Exec(`DELETE FROM user_identities WHERE user_id=$1 AND provider=$2`, userID, provider)
	return err
}

// Shared scan helper
func scanIdentity(row interface{ Scan(dest ...any) error }) (*oauth.UserIdentity, error) {
	var id oauth.UserIdentity
	if err := row.Scan(&id.ID, &id.UserID, &id.Provider, &id.ProviderUserID, &id.Email, &id.Username, &id.DisplayName, &id.AvatarURL, &id.RawProfile, &id.CreatedAt, &id.UpdatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &id, nil
}

// MSSQL Implementation

// EnsureUserIdentitiesSchemaMSSQL creates MSSQL table
func EnsureUserIdentitiesSchemaMSSQL(db *sql.DB) error {
	ddl := `IF NOT EXISTS (SELECT * FROM sys.objects WHERE object_id = OBJECT_ID(N'dbo.user_identities') AND type in (N'U'))
BEGIN
    CREATE TABLE dbo.[user_identities] (
        id BIGINT IDENTITY(1,1) PRIMARY KEY,
        user_id BIGINT NOT NULL FOREIGN KEY REFERENCES users(id) ON DELETE CASCADE,
        provider NVARCHAR(50) NOT NULL,
        provider_user_id NVARCHAR(190) NOT NULL,
        email NVARCHAR(190) NULL,
        username NVARCHAR(190) NULL,
        display_name NVARCHAR(190) NULL,
        avatar_url NVARCHAR(MAX) NULL,
        raw_profile NVARCHAR(MAX) NULL,
        created_at DATETIME2 NOT NULL DEFAULT SYSUTCDATETIME(),
        updated_at DATETIME2 NOT NULL DEFAULT SYSUTCDATETIME()
    );
    CREATE UNIQUE INDEX UX_user_identities_provider_provider_user ON dbo.[user_identities](provider, provider_user_id);
END`
	if _, err := db.Exec(ddl); err != nil {
		return fmt.Errorf("create user_identities (mssql): %w", err)
	}
	return nil
}

type mssqlIdentityRepository struct{ db *sql.DB }

func NewMSSQLIdentityRepository(db *sql.DB) *mssqlIdentityRepository {
	return &mssqlIdentityRepository{db: db}
}

func (r *mssqlIdentityRepository) Upsert(identity *oauth.UserIdentity) error {
	now := time.Now().UTC()
	if identity.CreatedAt.IsZero() {
		identity.CreatedAt = now
	}
	identity.UpdatedAt = now
	// MERGE by (provider, provider_user_id)
	q := `MERGE dbo.[user_identities] AS target
USING (VALUES (@p1, @p2)) AS src(provider, provider_user_id)
ON target.provider = src.provider AND target.provider_user_id = src.provider_user_id
WHEN MATCHED THEN UPDATE SET
  user_id=@p3,
  email=@p4,
  username=@p5,
  display_name=@p6,
  avatar_url=@p7,
  raw_profile=@p8,
  updated_at=@p10
WHEN NOT MATCHED THEN
  INSERT (user_id, provider, provider_user_id, email, username, display_name, avatar_url, raw_profile, created_at, updated_at)
  VALUES (@p3,@p1,@p2,@p4,@p5,@p6,@p7,@p8,@p9,@p10);`
	_, err := r.db.Exec(q,
		identity.Provider, identity.ProviderUserID,
		identity.UserID,
		identity.Email, identity.Username, identity.DisplayName, identity.AvatarURL, identity.RawProfile,
		identity.CreatedAt, identity.UpdatedAt,
	)
	return err
}

func (r *mssqlIdentityRepository) FindByProviderUser(provider, providerUserID string) (*oauth.UserIdentity, error) {
	row := r.db.QueryRow(`SELECT id, user_id, provider, provider_user_id, email, username, display_name, avatar_url, raw_profile, created_at, updated_at FROM dbo.[user_identities] WHERE provider=@p1 AND provider_user_id=@p2`, provider, providerUserID)
	return scanIdentity(row)
}

func (r *mssqlIdentityRepository) FindByUserAndProvider(userID int64, provider string) (*oauth.UserIdentity, error) {
	row := r.db.QueryRow(`SELECT id, user_id, provider, provider_user_id, email, username, display_name, avatar_url, raw_profile, created_at, updated_at FROM dbo.[user_identities] WHERE user_id=@p1 AND provider=@p2`, userID, provider)
	return scanIdentity(row)
}

func (r *mssqlIdentityRepository) ListByUser(userID int64) ([]oauth.UserIdentity, error) {
	rows, err := r.db.Query(`SELECT id, user_id, provider, provider_user_id, email, username, display_name, avatar_url, raw_profile, created_at, updated_at FROM dbo.[user_identities] WHERE user_id=@p1 ORDER BY provider`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []oauth.UserIdentity
	for rows.Next() {
		var id oauth.UserIdentity
		if err := rows.Scan(&id.ID, &id.UserID, &id.Provider, &id.ProviderUserID, &id.Email, &id.Username, &id.DisplayName, &id.AvatarURL, &id.RawProfile, &id.CreatedAt, &id.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (r *mssqlIdentityRepository) FindUserIDByEmail(email string) (*int64, error) {
	row := r.db.QueryRow(`SELECT TOP 1 user_id FROM dbo.[user_identities] WHERE LOWER(email)=LOWER(@p1)`, email)
	var uid int64
	if err := row.Scan(&uid); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &uid, nil
}

func (r *mssqlIdentityRepository) Delete(userID int64, provider string) error {
	_, err := r.db.Exec(`DELETE FROM dbo.[user_identities] WHERE user_id=@p1 AND provider=@p2`, userID, provider)
	return err
}
