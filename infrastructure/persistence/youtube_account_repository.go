package persistence

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"my-project/domain/model"
	"my-project/domain/repository"
)

// InMemoryYouTubeAccountRepository is an in-memory implementation of IYouTubeAccountRepository.
// This is suitable for early development and tests; replace with a DB-backed version later.
type InMemoryYouTubeAccountRepository struct {
	mu sync.RWMutex
	// accounts per user: slice to allow multiple
	accounts map[string][]*model.YouTubeAccount // key: userID
}

func NewInMemoryYouTubeAccountRepository() repository.IYouTubeAccountRepository {
	return &InMemoryYouTubeAccountRepository{accounts: make(map[string][]*model.YouTubeAccount)}
}

// Legacy: active account
func (r *InMemoryYouTubeAccountRepository) GetByUserID(ctx context.Context, userID string) (*model.YouTubeAccount, error) {
	return r.GetActiveByUserID(ctx, userID)
}

func (r *InMemoryYouTubeAccountRepository) GetActiveByUserID(ctx context.Context, userID string) (*model.YouTubeAccount, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	list := r.accounts[userID]
	for _, acc := range list {
		if acc.IsActive {
			return acc, nil
		}
	}
	return nil, nil
}

func (r *InMemoryYouTubeAccountRepository) GetByAccountID(ctx context.Context, userID, accountID string) (*model.YouTubeAccount, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, acc := range r.accounts[userID] {
		if acc.AccountID == accountID {
			return acc, nil
		}
	}
	return nil, nil
}

// GetAccountByAccountIDGlobal returns an account by account_id across all users.
func (r *InMemoryYouTubeAccountRepository) GetAccountByAccountIDGlobal(ctx context.Context, accountID string) (*model.YouTubeAccount, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if accountID == "" {
		return nil, nil
	}
	for uid, list := range r.accounts {
		_ = uid
		for _, acc := range list {
			if acc != nil && acc.AccountID == accountID {
				return acc, nil
			}
		}
	}
	return nil, nil
}

func (r *InMemoryYouTubeAccountRepository) ListByUserID(ctx context.Context, userID string) ([]*model.YouTubeAccount, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	cp := make([]*model.YouTubeAccount, 0, len(r.accounts[userID]))
	cp = append(cp, r.accounts[userID]...)
	return cp, nil
}

func (r *InMemoryYouTubeAccountRepository) SaveOrUpdateAccount(ctx context.Context, acc *model.YouTubeAccount) error { // legacy
	if acc == nil || acc.UserID == "" {
		return nil
	}
	active, _ := r.GetActiveByUserID(ctx, acc.UserID)
	if active == nil {
		acc.IsActive = true
		return r.CreateAccount(ctx, acc)
	}
	acc.AccountID = active.AccountID
	acc.IsActive = true
	return r.UpdateAccount(ctx, acc)
}

func (r *InMemoryYouTubeAccountRepository) CreateAccount(ctx context.Context, acc *model.YouTubeAccount) error {
	if acc == nil || acc.UserID == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if acc.AccountID == "" {
		acc.AccountID = uuid.New().String()
	}
	now := time.Now()
	if acc.CreatedAt.IsZero() {
		acc.CreatedAt = now
	}
	acc.UpdatedAt = now
	if acc.IsActive {
		for _, a := range r.accounts[acc.UserID] {
			a.IsActive = false
		}
	} else if len(r.accounts[acc.UserID]) == 0 {
		acc.IsActive = true
	}
	r.accounts[acc.UserID] = append(r.accounts[acc.UserID], acc)
	return nil
}

func (r *InMemoryYouTubeAccountRepository) UpdateAccount(ctx context.Context, acc *model.YouTubeAccount) error {
	if acc == nil || acc.UserID == "" || acc.AccountID == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.accounts[acc.UserID]
	for _, existing := range list {
		if existing.AccountID == acc.AccountID {
			existing.AccessToken = acc.AccessToken
			existing.RefreshToken = acc.RefreshToken
			existing.TokenExpiry = acc.TokenExpiry
			if acc.ChannelID != "" {
				existing.ChannelID = acc.ChannelID
			}
			if acc.ChannelTitle != "" {
				existing.ChannelTitle = acc.ChannelTitle
			}
			if len(acc.Scopes) > 0 {
				existing.Scopes = acc.Scopes
			}
			if acc.IsActive {
				for _, a := range list {
					a.IsActive = false
				}
				existing.IsActive = true
			} else {
				existing.IsActive = acc.IsActive
			}
			existing.UpdatedAt = time.Now()
			break
		}
	}
	return nil
}

func (r *InMemoryYouTubeAccountRepository) SetActive(ctx context.Context, userID, accountID string) error {
	if userID == "" || accountID == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, acc := range r.accounts[userID] {
		acc.IsActive = (acc.AccountID == accountID)
	}
	return nil
}

func (r *InMemoryYouTubeAccountRepository) DeleteAccountByID(ctx context.Context, userID, accountID string) error {
	if userID == "" || accountID == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.accounts[userID]
	filtered := list[:0]
	removedActive := false
	for _, acc := range list {
		if acc.AccountID == accountID {
			if acc.IsActive {
				removedActive = true
			}
			continue
		}
		filtered = append(filtered, acc)
	}
	r.accounts[userID] = filtered
	if removedActive && len(filtered) > 0 {
		filtered[0].IsActive = true
	}
	return nil
}

// ListAccounts returns paginated accounts (unordered deterministic by userID sorting not required now).
func (r *InMemoryYouTubeAccountRepository) ListAccounts(ctx context.Context, limit, offset int) ([]*model.YouTubeAccount, int, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	flat := []*model.YouTubeAccount{}
	for _, list := range r.accounts {
		flat = append(flat, list...)
	}
	total := len(flat)
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	if offset >= total {
		return []*model.YouTubeAccount{}, total, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return flat[offset:end], total, nil
}

// ListAccountsFiltered supports basic filtering and sorting in-memory for admin queries.
func (r *InMemoryYouTubeAccountRepository) ListAccountsFiltered(ctx context.Context, filter repository.YouTubeAccountListFilter) ([]*model.YouTubeAccount, int, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	flat := []*model.YouTubeAccount{}
	for uid, list := range r.accounts {
		if filter.UserID != "" && uid != filter.UserID {
			continue
		}
		for _, acc := range list {
			if acc == nil {
				continue
			}
			if filter.OwnerEmail != "" && !strings.EqualFold(acc.OwnerEmail, filter.OwnerEmail) {
				continue
			}
			if filter.ChannelID != "" && acc.ChannelID != filter.ChannelID {
				continue
			}
			if filter.ChannelTitle != "" && !strings.EqualFold(acc.ChannelTitle, filter.ChannelTitle) {
				continue
			}
			if filter.Q != "" {
				q := strings.ToLower(filter.Q)
				if !(strings.Contains(strings.ToLower(acc.OwnerEmail), q) || strings.Contains(strings.ToLower(acc.ChannelTitle), q)) {
					continue
				}
			}
			flat = append(flat, acc)
		}
	}
	// Sorting
	sortKey := strings.ToLower(strings.TrimSpace(filter.Sort))
	switch sortKey {
	case "created_at:asc":
		sort.SliceStable(flat, func(i, j int) bool { return flat[i].CreatedAt.Before(flat[j].CreatedAt) })
	case "channel_title:asc":
		sort.SliceStable(flat, func(i, j int) bool {
			return strings.ToLower(flat[i].ChannelTitle) < strings.ToLower(flat[j].ChannelTitle)
		})
	case "channel_title:desc":
		sort.SliceStable(flat, func(i, j int) bool {
			return strings.ToLower(flat[i].ChannelTitle) > strings.ToLower(flat[j].ChannelTitle)
		})
	default: // created_at:desc
		sort.SliceStable(flat, func(i, j int) bool { return flat[i].CreatedAt.After(flat[j].CreatedAt) })
	}
	total := len(flat)
	limit := filter.Limit
	offset := filter.Offset
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	if offset >= total {
		return []*model.YouTubeAccount{}, total, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return flat[offset:end], total, nil
}

// DeleteAccount removes the account for the given userID.
func (r *InMemoryYouTubeAccountRepository) DeleteAccount(ctx context.Context, userID string) error { // legacy delete active
	if userID == "" {
		return nil
	}
	acc, _ := r.GetActiveByUserID(ctx, userID)
	if acc == nil {
		return nil
	}
	return r.DeleteAccountByID(ctx, userID, acc.AccountID)
}

// FindByOwnerEmail returns first account for user with given owner email (case-insensitive)
func (r *InMemoryYouTubeAccountRepository) FindByOwnerEmail(ctx context.Context, userID, ownerEmail string) (*model.YouTubeAccount, error) {
	if userID == "" || ownerEmail == "" {
		return nil, nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, acc := range r.accounts[userID] {
		if strings.EqualFold(acc.OwnerEmail, ownerEmail) {
			return acc, nil
		}
	}
	return nil, nil
}
