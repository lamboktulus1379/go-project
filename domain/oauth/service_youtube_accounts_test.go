package oauth

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"my-project/domain/model"
	"my-project/domain/repository"

	"github.com/google/uuid"
)

// This test verifies multi-account behavior for YouTube provisioning via the unified OAuth callback:
// 1) First login with email A -> creates ACTIVE YouTube account owned by A
// 2) Second login with email B -> creates INACTIVE account owned by B (does NOT overwrite active A)
// 3) Re-login with email A -> updates existing A account (tokens/expiry) without creating a new one; remains ACTIVE
func TestHandleCallback_YouTube_MultiAccountProvisioning(t *testing.T) {
	ctx := context.Background()

	identRepo := newInMemoryIdentityRepo()
	userRepo := newInMemoryUserRepo()
	tokenRepo := newInMemoryTokenRepo()
	ytRepo := &testYouTubeRepo{accounts: make(map[string][]*model.YouTubeAccount)}

	// Fake adapter configured to map YouTube readonly scope to a youtube_* capability
	adapter := newFakeAdapter("google")
	// Ensure scopes map to a capability that starts with "youtube_" so the provisioning path runs
	adapter.scopesToCaps["https://www.googleapis.com/auth/youtube.readonly"] = "youtube_read"

	svc := NewOAuthServiceWithYouTube([]byte("state-secret"), time.Minute, "jwt-secret", time.Hour, identRepo, userRepo, tokenRepo, ytRepo, adapter)

	// Helper to generate a signed state for each auth cycle (optionally with explicit user id linking)
	mkState := func(provider string, userID *int64) string {
		rs := rawState{Nonce: "n", Provider: provider, UserID: userID, IssuedAtUnix: time.Now().Unix(), ExpiresAtUnix: time.Now().Add(1 * time.Minute).Unix()}
		s, err := SignState([]byte("state-secret"), rs)
		if err != nil {
			t.Fatalf("sign state: %v", err)
		}
		return s
	}

	// 1) First login with email A
	exp1 := time.Now().Add(90 * time.Minute)
	adapter.authResult = &AuthResult{
		Provider:       "google",
		ProviderUserID: "prov-A",
		Email:          "a@example.com",
		DisplayName:    "User A",
		Scopes:         []string{"openid", "https://www.googleapis.com/auth/youtube.readonly"},
		AccessToken:    "at-A1",
		RefreshToken:   "rt-A1",
		ExpiresAtUnix:  exp1.Unix(),
	}
	resp1, err := svc.HandleCallback(ctx, CallbackRequest{Provider: "google", State: mkState("google", nil), Code: "code"})
	if err != nil {
		t.Fatalf("HandleCallback(1) error: %v", err)
	}
	uidStr := fmt.Sprint(resp1.UserID)
	active1, _ := ytRepo.GetActiveByUserID(ctx, uidStr)
	if active1 == nil {
		t.Fatalf("expected an active account after first login")
	}
	if !active1.IsActive {
		t.Fatalf("first account should be active")
	}
	if active1.OwnerEmail != "a@example.com" {
		t.Fatalf("unexpected owner for first account: %q", active1.OwnerEmail)
	}
	if active1.AccessToken != "at-A1" || active1.RefreshToken != "rt-A1" {
		t.Fatalf("tokens not stored for first account")
	}

	// 2) Second login with different email B -> should create INACTIVE account
	exp2 := time.Now().Add(80 * time.Minute)
	adapter.authResult = &AuthResult{
		Provider:       "google",
		ProviderUserID: "prov-B",
		Email:          "b@example.com",
		DisplayName:    "User B",
		Scopes:         []string{"openid", "https://www.googleapis.com/auth/youtube.readonly"},
		AccessToken:    "at-B1",
		RefreshToken:   "rt-B1",
		ExpiresAtUnix:  exp2.Unix(),
	}
	if _, err := svc.HandleCallback(ctx, CallbackRequest{Provider: "google", State: mkState("google", &resp1.UserID), Code: "code2"}); err != nil {
		t.Fatalf("HandleCallback(2) error: %v", err)
	}
	list2, _ := ytRepo.ListByUserID(ctx, uidStr)
	if len(list2) != 2 {
		t.Fatalf("expected 2 accounts after second login, got %d", len(list2))
	}
	// active should remain A
	active2, _ := ytRepo.GetActiveByUserID(ctx, uidStr)
	if active2 == nil || active2.OwnerEmail != "a@example.com" || !active2.IsActive {
		t.Fatalf("active account should remain owner 'a@example.com', got %+v", active2)
	}
	// the other account should belong to B and be inactive
	var bAccFound bool
	for _, acc := range list2 {
		if acc.OwnerEmail == "b@example.com" {
			bAccFound = true
			if acc.IsActive {
				t.Fatalf("account for b@example.com must be inactive")
			}
			if acc.AccessToken != "at-B1" || acc.RefreshToken != "rt-B1" {
				t.Fatalf("tokens not stored for B account")
			}
		}
	}
	if !bAccFound {
		t.Fatalf("missing inactive account for b@example.com")
	}

	// 3) Re-login with email A -> should UPDATE existing A account (keep active), not create new
	exp3 := time.Now().Add(120 * time.Minute)
	adapter.authResult = &AuthResult{
		Provider:       "google",
		ProviderUserID: "prov-A", // same provider user id for A
		Email:          "a@example.com",
		DisplayName:    "User A",
		Scopes:         []string{"openid", "https://www.googleapis.com/auth/youtube.readonly"},
		AccessToken:    "at-A2", // updated tokens
		RefreshToken:   "rt-A2",
		ExpiresAtUnix:  exp3.Unix(),
	}
	if _, err := svc.HandleCallback(ctx, CallbackRequest{Provider: "google", State: mkState("google", &resp1.UserID), Code: "code3"}); err != nil {
		t.Fatalf("HandleCallback(3) error: %v", err)
	}
	list3, _ := ytRepo.ListByUserID(ctx, uidStr)
	if len(list3) != 2 {
		t.Fatalf("expected still 2 accounts after relogin, got %d", len(list3))
	}
	// Find A and verify tokens updated and still active
	var aAcc *struct {
		at     string
		rt     string
		active bool
	}
	for _, acc := range list3 {
		if acc.OwnerEmail == "a@example.com" {
			aAcc = &struct {
				at, rt string
				active bool
			}{at: acc.AccessToken, rt: acc.RefreshToken, active: acc.IsActive}
			break
		}
	}
	if aAcc == nil {
		t.Fatalf("missing account for a@example.com after relogin")
	}
	if aAcc.at != "at-A2" || aAcc.rt != "rt-A2" {
		t.Fatalf("expected A tokens to be updated, got at=%s rt=%s", aAcc.at, aAcc.rt)
	}
	if !aAcc.active {
		t.Fatalf("A account should remain active after relogin")
	}
}

// testYouTubeRepo is a minimal in-test implementation of the YouTube account repository
// to avoid import cycles with infrastructure packages.
type testYouTubeRepo struct {
	mu       sync.RWMutex
	accounts map[string][]*model.YouTubeAccount // key: userID
}

func (r *testYouTubeRepo) GetByUserID(ctx context.Context, userID string) (*model.YouTubeAccount, error) {
	return r.GetActiveByUserID(ctx, userID)
}

func (r *testYouTubeRepo) GetActiveByUserID(ctx context.Context, userID string) (*model.YouTubeAccount, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, acc := range r.accounts[userID] {
		if acc.IsActive {
			return acc, nil
		}
	}
	return nil, nil
}

func (r *testYouTubeRepo) GetByAccountID(ctx context.Context, userID, accountID string) (*model.YouTubeAccount, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, acc := range r.accounts[userID] {
		if acc.AccountID == accountID {
			return acc, nil
		}
	}
	return nil, nil
}

func (r *testYouTubeRepo) GetAccountByAccountIDGlobal(ctx context.Context, accountID string) (*model.YouTubeAccount, error) {
	if accountID == "" {
		return nil, nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, list := range r.accounts {
		for _, acc := range list {
			if acc.AccountID == accountID {
				return acc, nil
			}
		}
	}
	return nil, nil
}

func (r *testYouTubeRepo) ListByUserID(ctx context.Context, userID string) ([]*model.YouTubeAccount, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	cp := make([]*model.YouTubeAccount, 0, len(r.accounts[userID]))
	cp = append(cp, r.accounts[userID]...)
	return cp, nil
}

func (r *testYouTubeRepo) SaveOrUpdateAccount(ctx context.Context, acc *model.YouTubeAccount) error {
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

func (r *testYouTubeRepo) CreateAccount(ctx context.Context, acc *model.YouTubeAccount) error {
	if acc == nil || acc.UserID == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if acc.AccountID == "" {
		acc.AccountID = uuid.NewString()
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

func (r *testYouTubeRepo) UpdateAccount(ctx context.Context, acc *model.YouTubeAccount) error {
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
			if acc.OwnerEmail != "" {
				existing.OwnerEmail = acc.OwnerEmail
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

func (r *testYouTubeRepo) SetActive(ctx context.Context, userID, accountID string) error {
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

func (r *testYouTubeRepo) DeleteAccountByID(ctx context.Context, userID, accountID string) error {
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

func (r *testYouTubeRepo) ListAccounts(ctx context.Context, limit, offset int) ([]*model.YouTubeAccount, int, error) {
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

// ListAccountsFiltered is a simple pass-through to ListAccounts for test purposes.
func (r *testYouTubeRepo) ListAccountsFiltered(ctx context.Context, filter repository.YouTubeAccountListFilter) ([]*model.YouTubeAccount, int, error) {
	return r.ListAccounts(ctx, filter.Limit, filter.Offset)
}

func (r *testYouTubeRepo) DeleteAccount(ctx context.Context, userID string) error {
	if userID == "" {
		return nil
	}
	acc, _ := r.GetActiveByUserID(ctx, userID)
	if acc == nil {
		return nil
	}
	return r.DeleteAccountByID(ctx, userID, acc.AccountID)
}

func (r *testYouTubeRepo) FindByOwnerEmail(ctx context.Context, userID, ownerEmail string) (*model.YouTubeAccount, error) {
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
