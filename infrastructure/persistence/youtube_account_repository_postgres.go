package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"my-project/domain/model"
	"my-project/domain/repository"
)

// EnsureYouTubeAccountSchemaPostgres creates / migrates the youtube_accounts table for PostgreSQL.
func EnsureYouTubeAccountSchemaPostgres(db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	ddl := `CREATE TABLE IF NOT EXISTS youtube_accounts (
        user_id TEXT NOT NULL,
        account_id UUID NOT NULL,
        channel_id TEXT NULL,
        channel_title TEXT NULL,
		owner_email TEXT NULL,
        access_token TEXT NOT NULL,
        refresh_token TEXT NOT NULL,
        token_expiry TIMESTAMPTZ NULL,
        scopes JSONB NULL,
        is_active BOOLEAN NOT NULL DEFAULT FALSE,
        created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
        updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
    );`
	if _, err := db.Exec(ddl); err != nil {
		return fmt.Errorf("ensure table youtube_accounts (pg): %w", err)
	}
	// Add owner_email column for existing deployments
	if _, err := db.Exec(`ALTER TABLE IF EXISTS youtube_accounts ADD COLUMN IF NOT EXISTS owner_email TEXT NULL;`); err != nil {
		return fmt.Errorf("add column owner_email (pg): %w", err)
	}
	// Ensure index for listing by user
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS ix_youtube_accounts_user ON youtube_accounts(user_id);`); err != nil {
		return fmt.Errorf("create index user (pg): %w", err)
	}
	// Ensure partial unique index for single active account per user
	if _, err := db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS ux_youtube_accounts_user_active ON youtube_accounts(user_id) WHERE is_active = TRUE;`); err != nil {
		return fmt.Errorf("create unique active index (pg): %w", err)
	}
	return nil
}

// YouTubeAccountRepositoryPostgres implements IYouTubeAccountRepository for PostgreSQL.
type YouTubeAccountRepositoryPostgres struct {
	db *sql.DB
}

func NewYouTubeAccountRepositoryPostgres(db *sql.DB) repository.IYouTubeAccountRepository {
	return &YouTubeAccountRepositoryPostgres{db: db}
}

// Legacy: returns active account
func (r *YouTubeAccountRepositoryPostgres) GetByUserID(ctx context.Context, userID string) (*model.YouTubeAccount, error) {
	return r.GetActiveByUserID(ctx, userID)
}

func (r *YouTubeAccountRepositoryPostgres) GetActiveByUserID(ctx context.Context, userID string) (*model.YouTubeAccount, error) {
	if r.db == nil || userID == "" {
		return nil, nil
	}
	row := r.db.QueryRowContext(ctx, `SELECT account_id::TEXT, channel_id, channel_title, owner_email, access_token, refresh_token, token_expiry, COALESCE(scopes::TEXT, '') AS scopes, is_active, created_at, updated_at FROM youtube_accounts WHERE user_id=$1 AND is_active=TRUE`, userID)
	return scanAccountPostgres(row, userID)
}

func scanAccountPostgres(row *sql.Row, userID string) (*model.YouTubeAccount, error) {
	var acc model.YouTubeAccount
	acc.UserID = userID
	var tokenExpiry sql.NullTime
	var rawScopes sql.NullString
	var chID sql.NullString
	var chTitle sql.NullString
	var ownerEmail sql.NullString
	if err := row.Scan(&acc.AccountID, &chID, &chTitle, &ownerEmail, &acc.AccessToken, &acc.RefreshToken, &tokenExpiry, &rawScopes, &acc.IsActive, &acc.CreatedAt, &acc.UpdatedAt); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	if ownerEmail.Valid {
		acc.OwnerEmail = ownerEmail.String
	}
	if chID.Valid {
		acc.ChannelID = chID.String
	}
	if chTitle.Valid {
		acc.ChannelTitle = chTitle.String
	}
	if tokenExpiry.Valid {
		acc.TokenExpiry = tokenExpiry.Time
	}
	if rawScopes.Valid && rawScopes.String != "" {
		_ = json.Unmarshal([]byte(rawScopes.String), &acc.Scopes)
	}
	return &acc, nil
}

func (r *YouTubeAccountRepositoryPostgres) GetByAccountID(ctx context.Context, userID, accountID string) (*model.YouTubeAccount, error) {
	if r.db == nil || userID == "" || accountID == "" {
		return nil, nil
	}
	row := r.db.QueryRowContext(ctx, `SELECT account_id::TEXT, channel_id, channel_title, owner_email, access_token, refresh_token, token_expiry, COALESCE(scopes::TEXT, '') AS scopes, is_active, created_at, updated_at FROM youtube_accounts WHERE user_id=$1 AND account_id=$2`, userID, accountID)
	return scanAccountPostgres(row, userID)
}

// GetAccountByAccountIDGlobal returns an account by account_id across all users (admin use-case)
func (r *YouTubeAccountRepositoryPostgres) GetAccountByAccountIDGlobal(ctx context.Context, accountID string) (*model.YouTubeAccount, error) {
	if r.db == nil || accountID == "" {
		return nil, nil
	}
	row := r.db.QueryRowContext(ctx, `SELECT user_id, account_id::TEXT, channel_id, channel_title, owner_email, access_token, refresh_token, token_expiry, COALESCE(scopes::TEXT, ''), is_active, created_at, updated_at FROM youtube_accounts WHERE account_id=$1`, accountID)
	var acc model.YouTubeAccount
	var tokenExpiry sql.NullTime
	var rawScopes sql.NullString
	var chID sql.NullString
	var chTitle sql.NullString
	var ownerEmail sql.NullString
	if err := row.Scan(&acc.UserID, &acc.AccountID, &chID, &chTitle, &ownerEmail, &acc.AccessToken, &acc.RefreshToken, &tokenExpiry, &rawScopes, &acc.IsActive, &acc.CreatedAt, &acc.UpdatedAt); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	if ownerEmail.Valid {
		acc.OwnerEmail = ownerEmail.String
	}
	if chID.Valid {
		acc.ChannelID = chID.String
	}
	if chTitle.Valid {
		acc.ChannelTitle = chTitle.String
	}
	if tokenExpiry.Valid {
		acc.TokenExpiry = tokenExpiry.Time
	}
	if rawScopes.Valid && rawScopes.String != "" {
		_ = json.Unmarshal([]byte(rawScopes.String), &acc.Scopes)
	}
	return &acc, nil
}

// FindByOwnerEmail returns a user's account by owner_email (case-insensitive match)
func (r *YouTubeAccountRepositoryPostgres) FindByOwnerEmail(ctx context.Context, userID, ownerEmail string) (*model.YouTubeAccount, error) {
	if r.db == nil || userID == "" || ownerEmail == "" {
		return nil, nil
	}
	// Use ILIKE for case-insensitive match; limit 1
	row := r.db.QueryRowContext(ctx, `SELECT account_id::TEXT, channel_id, channel_title, owner_email, access_token, refresh_token, token_expiry, COALESCE(scopes::TEXT, '') AS scopes, is_active, created_at, updated_at FROM youtube_accounts WHERE user_id=$1 AND owner_email ILIKE $2 ORDER BY created_at ASC LIMIT 1`, userID, ownerEmail)
	return scanAccountPostgres(row, userID)
}

func (r *YouTubeAccountRepositoryPostgres) ListByUserID(ctx context.Context, userID string) ([]*model.YouTubeAccount, error) {
	if r.db == nil || userID == "" {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `SELECT account_id::TEXT, channel_id, channel_title, owner_email, access_token, refresh_token, token_expiry, COALESCE(scopes::TEXT, '') AS scopes, is_active, created_at, updated_at FROM youtube_accounts WHERE user_id=$1 ORDER BY created_at ASC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	res := []*model.YouTubeAccount{}
	for rows.Next() {
		var acc model.YouTubeAccount
		acc.UserID = userID
		var tokenExpiry sql.NullTime
		var rawScopes sql.NullString
		var chID sql.NullString
		var chTitle sql.NullString
		var ownerEmail sql.NullString
		if err := rows.Scan(&acc.AccountID, &chID, &chTitle, &ownerEmail, &acc.AccessToken, &acc.RefreshToken, &tokenExpiry, &rawScopes, &acc.IsActive, &acc.CreatedAt, &acc.UpdatedAt); err != nil {
			return nil, err
		}
		if ownerEmail.Valid {
			acc.OwnerEmail = ownerEmail.String
		}
		if chID.Valid {
			acc.ChannelID = chID.String
		}
		if chTitle.Valid {
			acc.ChannelTitle = chTitle.String
		}
		if tokenExpiry.Valid {
			acc.TokenExpiry = tokenExpiry.Time
		}
		if rawScopes.Valid && rawScopes.String != "" {
			_ = json.Unmarshal([]byte(rawScopes.String), &acc.Scopes)
		}
		res = append(res, &acc)
	}
	return res, nil
}

// Legacy SaveOrUpdateAccount (active only)
func (r *YouTubeAccountRepositoryPostgres) SaveOrUpdateAccount(ctx context.Context, acc *model.YouTubeAccount) error {
	if r.db == nil || acc == nil || acc.UserID == "" {
		return nil
	}
	existing, _ := r.GetActiveByUserID(ctx, acc.UserID)
	if existing == nil { // create new active
		if acc.AccountID == "" {
			acc.AccountID = uuid.New().String()
		}
		acc.IsActive = true
		return r.CreateAccount(ctx, acc)
	}
	acc.AccountID = existing.AccountID
	acc.IsActive = true
	return r.UpdateAccount(ctx, acc)
}

func (r *YouTubeAccountRepositoryPostgres) CreateAccount(ctx context.Context, acc *model.YouTubeAccount) error {
	if r.db == nil || acc == nil || acc.UserID == "" {
		return nil
	}
	if acc.AccountID == "" {
		acc.AccountID = uuid.New().String()
	}
	scopesJSON, _ := json.Marshal(acc.Scopes)
	now := time.Now().UTC()
	_, err := r.db.ExecContext(ctx, `INSERT INTO youtube_accounts (user_id, account_id, channel_id, channel_title, owner_email, access_token, refresh_token, token_expiry, scopes, is_active, created_at, updated_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9::jsonb,$10,$11,$11)`, acc.UserID, acc.AccountID, nullEmpty(acc.ChannelID), nullEmpty(acc.ChannelTitle), nullEmpty(acc.OwnerEmail), acc.AccessToken, acc.RefreshToken, nullTime(acc.TokenExpiry), string(scopesJSON), acc.IsActive, now)
	return err
}

func (r *YouTubeAccountRepositoryPostgres) UpdateAccount(ctx context.Context, acc *model.YouTubeAccount) error {
	if r.db == nil || acc == nil || acc.UserID == "" || acc.AccountID == "" {
		return nil
	}
	scopesJSON, _ := json.Marshal(acc.Scopes)
	now := time.Now().UTC()
	res, err := r.db.ExecContext(ctx, `UPDATE youtube_accounts SET channel_id=$3, channel_title=$4, owner_email=$5, access_token=$6, refresh_token=$7, token_expiry=$8, scopes=$9::jsonb, is_active=$10, updated_at=$11 WHERE user_id=$1 AND account_id=$2`, acc.UserID, acc.AccountID, nullEmpty(acc.ChannelID), nullEmpty(acc.ChannelTitle), nullEmpty(acc.OwnerEmail), acc.AccessToken, acc.RefreshToken, nullTime(acc.TokenExpiry), string(scopesJSON), acc.IsActive, now)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return errors.New("account not found")
	}
	return nil
}

func (r *YouTubeAccountRepositoryPostgres) SetActive(ctx context.Context, userID, accountID string) error {
	if r.db == nil || userID == "" || accountID == "" {
		return nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	if _, err = tx.ExecContext(ctx, `UPDATE youtube_accounts SET is_active=FALSE WHERE user_id=$1 AND is_active=TRUE`, userID); err != nil {
		return err
	}
	res, err2 := tx.ExecContext(ctx, `UPDATE youtube_accounts SET is_active=TRUE WHERE user_id=$1 AND account_id=$2`, userID, accountID)
	if err2 != nil {
		return err2
	}
	rows, _ := res.RowsAffected()
	if rows == 0 {
		_ = tx.Rollback()
		return errors.New("account not found")
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return nil
}

func (r *YouTubeAccountRepositoryPostgres) ListAccounts(ctx context.Context, limit, offset int) ([]*model.YouTubeAccount, int, error) {
	if r.db == nil {
		return nil, 0, nil
	}
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM youtube_accounts`).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := r.db.QueryContext(ctx, `SELECT user_id, account_id::TEXT, channel_id, channel_title, owner_email, access_token, refresh_token, token_expiry, COALESCE(scopes::TEXT, '') AS scopes, is_active, created_at, updated_at FROM youtube_accounts ORDER BY created_at DESC LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []*model.YouTubeAccount{}
	for rows.Next() {
		var acc model.YouTubeAccount
		var tokenExpiry sql.NullTime
		var rawScopes sql.NullString
		var chID sql.NullString
		var chTitle sql.NullString
		var ownerEmail sql.NullString
		if err := rows.Scan(&acc.UserID, &acc.AccountID, &chID, &chTitle, &ownerEmail, &acc.AccessToken, &acc.RefreshToken, &tokenExpiry, &rawScopes, &acc.IsActive, &acc.CreatedAt, &acc.UpdatedAt); err != nil {
			return nil, 0, err
		}
		if ownerEmail.Valid {
			acc.OwnerEmail = ownerEmail.String
		}
		if chID.Valid {
			acc.ChannelID = chID.String
		}
		if chTitle.Valid {
			acc.ChannelTitle = chTitle.String
		}
		if tokenExpiry.Valid {
			acc.TokenExpiry = tokenExpiry.Time
		}
		if rawScopes.Valid && rawScopes.String != "" {
			_ = json.Unmarshal([]byte(rawScopes.String), &acc.Scopes)
		}
		out = append(out, &acc)
	}
	return out, total, nil
}

// ListAccountsFiltered returns paginated accounts with optional filters and sorting.
func (r *YouTubeAccountRepositoryPostgres) ListAccountsFiltered(ctx context.Context, filter repository.YouTubeAccountListFilter) ([]*model.YouTubeAccount, int, error) {
	if r.db == nil {
		return nil, 0, nil
	}
	// Build WHERE clauses
	where := "WHERE 1=1"
	args := []interface{}{}
	ai := 1
	if filter.UserID != "" {
		where += fmt.Sprintf(" AND user_id=$%d", ai)
		args = append(args, filter.UserID)
		ai++
	}
	if filter.OwnerEmail != "" {
		where += fmt.Sprintf(" AND owner_email ILIKE $%d", ai)
		args = append(args, filter.OwnerEmail)
		ai++
	}
	if filter.ChannelID != "" {
		where += fmt.Sprintf(" AND channel_id=$%d", ai)
		args = append(args, filter.ChannelID)
		ai++
	}
	if filter.ChannelTitle != "" {
		where += fmt.Sprintf(" AND channel_title ILIKE $%d", ai)
		args = append(args, filter.ChannelTitle)
		ai++
	}
	if filter.Q != "" {
		where += fmt.Sprintf(" AND (LOWER(owner_email) LIKE LOWER($%d) OR LOWER(channel_title) LIKE LOWER($%d))", ai, ai)
		args = append(args, "%"+filter.Q+"%")
		ai++
	}
	// Sorting allowlist
	order := "ORDER BY created_at DESC"
	switch strings.ToLower(strings.TrimSpace(filter.Sort)) {
	case "created_at:asc":
		order = "ORDER BY created_at ASC"
	case "channel_title:asc":
		order = "ORDER BY channel_title ASC NULLS LAST"
	case "channel_title:desc":
		order = "ORDER BY channel_title DESC NULLS LAST"
	}
	limit := filter.Limit
	offset := filter.Offset
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}

	// Count
	countQuery := fmt.Sprintf("SELECT COUNT(1) FROM youtube_accounts %s", where)
	var total int
	if err := r.db.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	// Data
	argsWithPage := append([]interface{}{}, args...)
	argsWithPage = append(argsWithPage, limit, offset)
	dataQuery := fmt.Sprintf(`SELECT user_id, account_id::TEXT, channel_id, channel_title, owner_email, access_token, refresh_token, token_expiry, COALESCE(scopes::TEXT, '') AS scopes, is_active, created_at, updated_at FROM youtube_accounts %s %s LIMIT $%d OFFSET $%d`, where, order, ai, ai+1)
	rows, err := r.db.QueryContext(ctx, dataQuery, argsWithPage...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []*model.YouTubeAccount{}
	for rows.Next() {
		var acc model.YouTubeAccount
		var tokenExpiry sql.NullTime
		var rawScopes sql.NullString
		var chID sql.NullString
		var chTitle sql.NullString
		var ownerEmail sql.NullString
		if err := rows.Scan(&acc.UserID, &acc.AccountID, &chID, &chTitle, &ownerEmail, &acc.AccessToken, &acc.RefreshToken, &tokenExpiry, &rawScopes, &acc.IsActive, &acc.CreatedAt, &acc.UpdatedAt); err != nil {
			return nil, 0, err
		}
		if ownerEmail.Valid {
			acc.OwnerEmail = ownerEmail.String
		}
		if chID.Valid {
			acc.ChannelID = chID.String
		}
		if chTitle.Valid {
			acc.ChannelTitle = chTitle.String
		}
		if tokenExpiry.Valid {
			acc.TokenExpiry = tokenExpiry.Time
		}
		if rawScopes.Valid && rawScopes.String != "" {
			_ = json.Unmarshal([]byte(rawScopes.String), &acc.Scopes)
		}
		out = append(out, &acc)
	}
	return out, total, nil
}

func (r *YouTubeAccountRepositoryPostgres) DeleteAccount(ctx context.Context, userID string) error { // legacy delete active
	if r.db == nil || userID == "" {
		return nil
	}
	acc, _ := r.GetActiveByUserID(ctx, userID)
	if acc == nil {
		return nil
	}
	return r.DeleteAccountByID(ctx, userID, acc.AccountID)
}

func (r *YouTubeAccountRepositoryPostgres) DeleteAccountByID(ctx context.Context, userID, accountID string) error {
	if r.db == nil || userID == "" || accountID == "" {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `DELETE FROM youtube_accounts WHERE user_id=$1 AND account_id=$2`, userID, accountID)
	return err
}
