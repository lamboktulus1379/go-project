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

// EnsureYouTubeAccountSchemaMSSQL creates the youtube_accounts table if it does not exist.
func EnsureYouTubeAccountSchemaMSSQL(db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	// Original single-account schema creation
	ddl := `IF NOT EXISTS (SELECT * FROM sys.objects WHERE object_id = OBJECT_ID(N'dbo.youtube_accounts') AND type in (N'U'))
BEGIN
	CREATE TABLE dbo.youtube_accounts (
		user_id NVARCHAR(128) NOT NULL,
		account_id UNIQUEIDENTIFIER NOT NULL,
		channel_id NVARCHAR(128) NULL,
		channel_title NVARCHAR(512) NULL,
		owner_email NVARCHAR(320) NULL,
		access_token NVARCHAR(MAX) NOT NULL,
		refresh_token NVARCHAR(MAX) NOT NULL,
		token_expiry DATETIMEOFFSET NULL,
		scopes NVARCHAR(MAX) NULL,
		is_active BIT NOT NULL DEFAULT 0,
		created_at DATETIMEOFFSET NOT NULL DEFAULT SYSUTCDATETIME(),
		updated_at DATETIMEOFFSET NOT NULL DEFAULT SYSUTCDATETIME()
	);
	CREATE INDEX IX_youtube_accounts_user ON dbo.youtube_accounts(user_id);
END`
	if _, err := db.Exec(ddl); err != nil {
		return fmt.Errorf("ensure table youtube_accounts (mssql): %w", err)
	}
	// owner_email column (nullable)
	if _, err := db.Exec(`IF COL_LENGTH('dbo.youtube_accounts','owner_email') IS NULL BEGIN ALTER TABLE dbo.youtube_accounts ADD owner_email NVARCHAR(320) NULL; END`); err != nil {
		return fmt.Errorf("add owner_email: %w", err)
	}
	// Add missing columns for migration from legacy single-account version.
	// account_id
	if _, err := db.Exec(`IF COL_LENGTH('dbo.youtube_accounts','account_id') IS NULL BEGIN ALTER TABLE dbo.youtube_accounts ADD account_id UNIQUEIDENTIFIER NULL; UPDATE dbo.youtube_accounts SET account_id = NEWID() WHERE account_id IS NULL; END`); err != nil {
		return fmt.Errorf("add account_id: %w", err)
	}
	// is_active
	if _, err := db.Exec(`IF COL_LENGTH('dbo.youtube_accounts','is_active') IS NULL BEGIN ALTER TABLE dbo.youtube_accounts ADD is_active BIT NOT NULL DEFAULT 0; END`); err != nil {
		return fmt.Errorf("add is_active: %w", err)
	}
	// If legacy primary key on user_id only (cannot easily detect), ensure composite uniqueness not enforced; allow multiple rows.
	// We cannot drop primary key blindly; assume earlier version used PRIMARY KEY(user_id). Attempt safe drop.
	_, _ = db.Exec(`IF EXISTS (SELECT 1 FROM sys.key_constraints kc JOIN sys.tables t ON kc.parent_object_id = t.object_id WHERE kc.[type] = 'PK' AND t.name='youtube_accounts') AND NOT EXISTS (SELECT 1 FROM sys.indexes i WHERE i.name='PK_youtube_accounts_user_account')
	BEGIN
		DECLARE @pkname nvarchar(200) = (SELECT kc.name FROM sys.key_constraints kc JOIN sys.tables t ON kc.parent_object_id=t.object_id WHERE kc.[type]='PK' AND t.name='youtube_accounts');
		EXEC('ALTER TABLE dbo.youtube_accounts DROP CONSTRAINT ' + @pkname);
	END`)
	// Ensure filtered unique index for single active account per user.
	_, _ = db.Exec(`IF NOT EXISTS (SELECT 1 FROM sys.indexes WHERE name='UX_youtube_accounts_user_active') BEGIN CREATE UNIQUE INDEX UX_youtube_accounts_user_active ON dbo.youtube_accounts(user_id) WHERE is_active=1; END`)
	return nil
}

// YouTubeAccountRepositoryMSSQL implements IYouTubeAccountRepository for MSSQL using database/sql.
type YouTubeAccountRepositoryMSSQL struct {
	db *sql.DB
}

func NewYouTubeAccountRepositoryMSSQL(db *sql.DB) repository.IYouTubeAccountRepository {
	return &YouTubeAccountRepositoryMSSQL{db: db}
}

// Legacy: returns active account
func (r *YouTubeAccountRepositoryMSSQL) GetByUserID(ctx context.Context, userID string) (*model.YouTubeAccount, error) {
	return r.GetActiveByUserID(ctx, userID)
}

func (r *YouTubeAccountRepositoryMSSQL) GetActiveByUserID(ctx context.Context, userID string) (*model.YouTubeAccount, error) {
	if r.db == nil || userID == "" {
		return nil, nil
	}
	row := r.db.QueryRowContext(ctx, `SELECT account_id, channel_id, channel_title, owner_email, access_token, refresh_token, token_expiry, scopes, is_active, created_at, updated_at FROM dbo.youtube_accounts WHERE user_id=@p1 AND is_active=1`, userID)
	return scanAccount(row, userID)
}

func scanAccount(row *sql.Row, userID string) (*model.YouTubeAccount, error) {
	var acc model.YouTubeAccount
	acc.UserID = userID
	var tokenExpiry sql.NullTime
	var rawScopes sql.NullString
	var ownerEmail sql.NullString
	if err := row.Scan(&acc.AccountID, &acc.ChannelID, &acc.ChannelTitle, &ownerEmail, &acc.AccessToken, &acc.RefreshToken, &tokenExpiry, &rawScopes, &acc.IsActive, &acc.CreatedAt, &acc.UpdatedAt); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	if ownerEmail.Valid {
		acc.OwnerEmail = ownerEmail.String
	}
	if tokenExpiry.Valid {
		acc.TokenExpiry = tokenExpiry.Time
	}
	if rawScopes.Valid && rawScopes.String != "" {
		_ = json.Unmarshal([]byte(rawScopes.String), &acc.Scopes)
	}
	return &acc, nil
}

func (r *YouTubeAccountRepositoryMSSQL) GetByAccountID(ctx context.Context, userID, accountID string) (*model.YouTubeAccount, error) {
	if r.db == nil || userID == "" || accountID == "" {
		return nil, nil
	}
	row := r.db.QueryRowContext(ctx, `SELECT account_id, channel_id, channel_title, owner_email, access_token, refresh_token, token_expiry, scopes, is_active, created_at, updated_at FROM dbo.youtube_accounts WHERE user_id=@p1 AND account_id=@p2`, userID, accountID)
	return scanAccount(row, userID)
}

// GetAccountByAccountIDGlobal returns account by account_id across all users (admin use-case)
func (r *YouTubeAccountRepositoryMSSQL) GetAccountByAccountIDGlobal(ctx context.Context, accountID string) (*model.YouTubeAccount, error) {
	if r.db == nil || accountID == "" {
		return nil, nil
	}
	row := r.db.QueryRowContext(ctx, `SELECT user_id, account_id, channel_id, channel_title, owner_email, access_token, refresh_token, token_expiry, scopes, is_active, created_at, updated_at FROM dbo.youtube_accounts WHERE account_id=@p1`, accountID)
	// We need a variant of scan that captures user_id; reuse scan then set UserID
	var acc model.YouTubeAccount
	var tokenExpiry sql.NullTime
	var rawScopes sql.NullString
	var ownerEmail sql.NullString
	if err := row.Scan(&acc.UserID, &acc.AccountID, &acc.ChannelID, &acc.ChannelTitle, &ownerEmail, &acc.AccessToken, &acc.RefreshToken, &tokenExpiry, &rawScopes, &acc.IsActive, &acc.CreatedAt, &acc.UpdatedAt); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	if ownerEmail.Valid {
		acc.OwnerEmail = ownerEmail.String
	}
	if tokenExpiry.Valid {
		acc.TokenExpiry = tokenExpiry.Time
	}
	if rawScopes.Valid && rawScopes.String != "" {
		_ = json.Unmarshal([]byte(rawScopes.String), &acc.Scopes)
	}
	return &acc, nil
}

// FindByOwnerEmail returns first account for user with matching owner email (case-insensitive)
func (r *YouTubeAccountRepositoryMSSQL) FindByOwnerEmail(ctx context.Context, userID, ownerEmail string) (*model.YouTubeAccount, error) {
	if r.db == nil || userID == "" || ownerEmail == "" {
		return nil, nil
	}
	row := r.db.QueryRowContext(ctx, `SELECT TOP 1 account_id, channel_id, channel_title, owner_email, access_token, refresh_token, token_expiry, scopes, is_active, created_at, updated_at FROM dbo.youtube_accounts WHERE user_id=@p1 AND LOWER(owner_email)=LOWER(@p2) ORDER BY created_at ASC`, userID, ownerEmail)
	return scanAccount(row, userID)
}

func (r *YouTubeAccountRepositoryMSSQL) ListByUserID(ctx context.Context, userID string) ([]*model.YouTubeAccount, error) {
	if r.db == nil || userID == "" {
		return nil, nil
	}
	q := `SELECT account_id, channel_id, channel_title, owner_email, access_token, refresh_token, token_expiry, scopes, is_active, created_at, updated_at FROM dbo.youtube_accounts WHERE user_id=@p1 ORDER BY created_at ASC`
	rows, err := r.db.QueryContext(ctx, q, userID)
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
		var ownerEmail sql.NullString
		if err := rows.Scan(&acc.AccountID, &acc.ChannelID, &acc.ChannelTitle, &ownerEmail, &acc.AccessToken, &acc.RefreshToken, &tokenExpiry, &rawScopes, &acc.IsActive, &acc.CreatedAt, &acc.UpdatedAt); err != nil {
			return nil, err
		}
		if ownerEmail.Valid {
			acc.OwnerEmail = ownerEmail.String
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

// Legacy: SaveOrUpdateAccount maps to CreateAccount if none active else Update active.
func (r *YouTubeAccountRepositoryMSSQL) SaveOrUpdateAccount(ctx context.Context, acc *model.YouTubeAccount) error {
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
	// reuse account_id
	acc.AccountID = existing.AccountID
	acc.IsActive = true
	return r.UpdateAccount(ctx, acc)
}

func (r *YouTubeAccountRepositoryMSSQL) CreateAccount(ctx context.Context, acc *model.YouTubeAccount) error {
	if r.db == nil || acc == nil || acc.UserID == "" {
		return nil
	}
	if acc.AccountID == "" {
		acc.AccountID = uuid.New().String()
	}
	scopesJSON, _ := json.Marshal(acc.Scopes)
	now := time.Now().UTC()
	_, err := r.db.ExecContext(ctx, `INSERT INTO dbo.youtube_accounts (user_id, account_id, channel_id, channel_title, owner_email, access_token, refresh_token, token_expiry, scopes, is_active, created_at, updated_at) VALUES (@p1,@p2,@p3,@p4,@p5,@p6,@p7,@p8,@p9,@p10,@p11,@p11)`, acc.UserID, acc.AccountID, nullEmpty(acc.ChannelID), nullEmpty(acc.ChannelTitle), nullEmpty(acc.OwnerEmail), acc.AccessToken, acc.RefreshToken, nullTime(acc.TokenExpiry), string(scopesJSON), boolToBit(acc.IsActive), now)
	return err
}

func (r *YouTubeAccountRepositoryMSSQL) UpdateAccount(ctx context.Context, acc *model.YouTubeAccount) error {
	if r.db == nil || acc == nil || acc.UserID == "" || acc.AccountID == "" {
		return nil
	}
	scopesJSON, _ := json.Marshal(acc.Scopes)
	now := time.Now().UTC()
	res, err := r.db.ExecContext(ctx, `UPDATE dbo.youtube_accounts SET channel_id=@p3, channel_title=@p4, owner_email=@p5, access_token=@p6, refresh_token=@p7, token_expiry=@p8, scopes=@p9, is_active=@p10, updated_at=@p11 WHERE user_id=@p1 AND account_id=@p2`, acc.UserID, acc.AccountID, nullEmpty(acc.ChannelID), nullEmpty(acc.ChannelTitle), nullEmpty(acc.OwnerEmail), acc.AccessToken, acc.RefreshToken, nullTime(acc.TokenExpiry), string(scopesJSON), boolToBit(acc.IsActive), now)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return errors.New("account not found")
	}
	return nil
}

func (r *YouTubeAccountRepositoryMSSQL) SetActive(ctx context.Context, userID, accountID string) error {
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
	if _, err = tx.ExecContext(ctx, `UPDATE dbo.youtube_accounts SET is_active=0 WHERE user_id=@p1 AND is_active=1`, userID); err != nil {
		return err
	}
	res, err2 := tx.ExecContext(ctx, `UPDATE dbo.youtube_accounts SET is_active=1 WHERE user_id=@p1 AND account_id=@p2`, userID, accountID)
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

// ListAccounts returns accounts with naive pagination; total count returned for UI purposes.
func (r *YouTubeAccountRepositoryMSSQL) ListAccounts(ctx context.Context, limit, offset int) ([]*model.YouTubeAccount, int, error) {
	if r.db == nil {
		return nil, 0, nil
	}
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	// Total count
	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM dbo.youtube_accounts`).Scan(&total); err != nil {
		return nil, 0, err
	}
	q := `SELECT user_id, account_id, channel_id, channel_title, owner_email, access_token, refresh_token, token_expiry, scopes, is_active, created_at, updated_at
FROM dbo.youtube_accounts
ORDER BY created_at DESC
OFFSET @p1 ROWS FETCH NEXT @p2 ROWS ONLY`
	rows, err := r.db.QueryContext(ctx, q, offset, limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	res := []*model.YouTubeAccount{}
	for rows.Next() {
		var acc model.YouTubeAccount
		var tokenExpiry sql.NullTime
		var rawScopes sql.NullString
		var ownerEmail sql.NullString
		if err := rows.Scan(&acc.UserID, &acc.AccountID, &acc.ChannelID, &acc.ChannelTitle, &ownerEmail, &acc.AccessToken, &acc.RefreshToken, &tokenExpiry, &rawScopes, &acc.IsActive, &acc.CreatedAt, &acc.UpdatedAt); err != nil {
			return nil, 0, err
		}
		if ownerEmail.Valid {
			acc.OwnerEmail = ownerEmail.String
		}
		if tokenExpiry.Valid {
			acc.TokenExpiry = tokenExpiry.Time
		}
		if rawScopes.Valid && rawScopes.String != "" {
			_ = json.Unmarshal([]byte(rawScopes.String), &acc.Scopes)
		}
		res = append(res, &acc)
	}
	return res, total, nil
}

// ListAccountsFiltered returns paginated accounts with optional filters and sorting for MSSQL.
func (r *YouTubeAccountRepositoryMSSQL) ListAccountsFiltered(ctx context.Context, filter repository.YouTubeAccountListFilter) ([]*model.YouTubeAccount, int, error) {
	if r.db == nil {
		return nil, 0, nil
	}
	if filter.Limit <= 0 {
		filter.Limit = 50
	}
	if filter.Offset < 0 {
		filter.Offset = 0
	}
	// Build WHERE
	where := "WHERE 1=1"
	args := []interface{}{}
	if filter.UserID != "" {
		where += " AND user_id=@p" + fmt.Sprint(len(args)+1)
		args = append(args, filter.UserID)
	}
	if filter.OwnerEmail != "" {
		where += " AND LOWER(owner_email)=LOWER(@p" + fmt.Sprint(len(args)+1) + ")"
		args = append(args, filter.OwnerEmail)
	}
	if filter.ChannelID != "" {
		where += " AND channel_id=@p" + fmt.Sprint(len(args)+1)
		args = append(args, filter.ChannelID)
	}
	if filter.ChannelTitle != "" {
		where += " AND LOWER(channel_title)=LOWER(@p" + fmt.Sprint(len(args)+1) + ")"
		args = append(args, filter.ChannelTitle)
	}
	if filter.Q != "" {
		where += " AND (LOWER(owner_email) LIKE LOWER(@p" + fmt.Sprint(len(args)+1) + ") OR LOWER(channel_title) LIKE LOWER(@p" + fmt.Sprint(len(args)+1) + "))"
		args = append(args, "%"+filter.Q+"%")
	}
	// Sort allowlist
	order := "ORDER BY created_at DESC"
	switch strings.ToLower(strings.TrimSpace(filter.Sort)) {
	case "created_at:asc":
		order = "ORDER BY created_at ASC"
	case "channel_title:asc":
		order = "ORDER BY channel_title ASC"
	case "channel_title:desc":
		order = "ORDER BY channel_title DESC"
	}
	// Total count
	countQuery := "SELECT COUNT(1) FROM dbo.youtube_accounts " + where
	var total int
	if err := r.db.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	// Data query
	dataQuery := `SELECT user_id, account_id, channel_id, channel_title, owner_email, access_token, refresh_token, token_expiry, scopes, is_active, created_at, updated_at
FROM dbo.youtube_accounts ` + where + " " + order + `
OFFSET @p%v ROWS FETCH NEXT @p%v ROWS ONLY`
	// Append paging params
	argsWithPage := append([]interface{}{}, args...)
	argsWithPage = append(argsWithPage, filter.Offset, filter.Limit)
	// Replace placeholders for OFFSET/FETCH which are last two params
	dataQuery = fmt.Sprintf(dataQuery, len(argsWithPage)-1, len(argsWithPage))
	rows, err := r.db.QueryContext(ctx, dataQuery, argsWithPage...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	res := []*model.YouTubeAccount{}
	for rows.Next() {
		var acc model.YouTubeAccount
		var tokenExpiry sql.NullTime
		var rawScopes sql.NullString
		var ownerEmail sql.NullString
		if err := rows.Scan(&acc.UserID, &acc.AccountID, &acc.ChannelID, &acc.ChannelTitle, &ownerEmail, &acc.AccessToken, &acc.RefreshToken, &tokenExpiry, &rawScopes, &acc.IsActive, &acc.CreatedAt, &acc.UpdatedAt); err != nil {
			return nil, 0, err
		}
		if ownerEmail.Valid {
			acc.OwnerEmail = ownerEmail.String
		}
		if tokenExpiry.Valid {
			acc.TokenExpiry = tokenExpiry.Time
		}
		if rawScopes.Valid && rawScopes.String != "" {
			_ = json.Unmarshal([]byte(rawScopes.String), &acc.Scopes)
		}
		res = append(res, &acc)
	}
	return res, total, nil
}

// DeleteAccount deletes the record for the given userID.
func (r *YouTubeAccountRepositoryMSSQL) DeleteAccount(ctx context.Context, userID string) error { // legacy delete active
	if r.db == nil || userID == "" {
		return nil
	}
	acc, _ := r.GetActiveByUserID(ctx, userID)
	if acc == nil {
		return nil
	}
	return r.DeleteAccountByID(ctx, userID, acc.AccountID)
}

func (r *YouTubeAccountRepositoryMSSQL) DeleteAccountByID(ctx context.Context, userID, accountID string) error {
	if r.db == nil || userID == "" || accountID == "" {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `DELETE FROM dbo.youtube_accounts WHERE user_id=@p1 AND account_id=@p2`, userID, accountID)
	return err
}

func boolToBit(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullEmpty(v string) interface{} {
	if v == "" {
		return nil
	}
	return v
}
func nullTime(t time.Time) interface{} {
	if t.IsZero() {
		return nil
	}
	return t
}
