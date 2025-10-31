package repository

import (
	"context"
	"my-project/domain/model"
)

// IYouTubeAccountRepository defines persistence operations for per-user YouTube accounts.
// Initial implementation may be in-memory; later can be backed by a database.
type IYouTubeAccountRepository interface {
	// (Legacy) GetByUserID returns the ACTIVE YouTubeAccount for the given user, or nil if none.
	GetByUserID(ctx context.Context, userID string) (*model.YouTubeAccount, error)
	// (Legacy) SaveOrUpdateAccount upserts a single (active) account; now maps to CreateOrUpdateActive.
	SaveOrUpdateAccount(ctx context.Context, acc *model.YouTubeAccount) error

	// Multi-account methods
	// ListByUserID returns all accounts for a specific user.
	ListByUserID(ctx context.Context, userID string) ([]*model.YouTubeAccount, error)
	// GetByAccountID returns a specific account owned by user.
	GetByAccountID(ctx context.Context, userID, accountID string) (*model.YouTubeAccount, error)
	// GetAccountByAccountIDGlobal returns an account by account_id across all users (admin use-case). Returns (nil,nil) if not found.
	GetAccountByAccountIDGlobal(ctx context.Context, accountID string) (*model.YouTubeAccount, error)
	// GetActiveByUserID returns the currently active account for a user.
	GetActiveByUserID(ctx context.Context, userID string) (*model.YouTubeAccount, error)
	// FindByOwnerEmail returns the first account for user with matching owner email (case-insensitive if repository supports), or nil if none.
	FindByOwnerEmail(ctx context.Context, userID, ownerEmail string) (*model.YouTubeAccount, error)
	// CreateAccount inserts a new account (not active unless specified by caller logic).
	CreateAccount(ctx context.Context, acc *model.YouTubeAccount) error
	// UpdateAccount updates fields of an existing account.
	UpdateAccount(ctx context.Context, acc *model.YouTubeAccount) error
	// SetActive ensures only the specified account is active for the user.
	SetActive(ctx context.Context, userID, accountID string) error
	// DeleteAccountByID removes a specific account.
	DeleteAccountByID(ctx context.Context, userID, accountID string) error
	// DeleteAccount (legacy) removes the active account (maps to DeleteAccountByID of active if present).
	DeleteAccount(ctx context.Context, userID string) error
	// ListAccounts (legacy, system-wide) returns paginated slice across users.
	ListAccounts(ctx context.Context, limit, offset int) ([]*model.YouTubeAccount, int, error)
	// ListAccountsFiltered returns paginated accounts across users with optional filters and sorting.
	ListAccountsFiltered(ctx context.Context, filter YouTubeAccountListFilter) ([]*model.YouTubeAccount, int, error)
}

// YouTubeAccountListFilter provides server-side filters and sorting for admin listing.
// All string filters are case-insensitive when supported by the repository.
type YouTubeAccountListFilter struct {
	UserID       string // exact match when non-empty
	OwnerEmail   string // exact match when non-empty
	ChannelID    string // exact match when non-empty
	ChannelTitle string // exact match when non-empty
	Q            string // fuzzy match (owner_email, channel_title)
	// Sort supports a small allowlist: created_at:desc (default), created_at:asc, channel_title:asc, channel_title:desc
	Sort   string
	Limit  int
	Offset int
}
