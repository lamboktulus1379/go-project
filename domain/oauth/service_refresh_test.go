package oauth

import (
	"context"
	"errors"
	"testing"
	"time"

	"my-project/domain/model"
)

func TestRefreshIfNeeded_NoTokenRepo(t *testing.T) {
	svc := &service{adapters: map[string]OAuthProviderAdapter{"google": newFakeAdapter("google")}}
	if err := svc.RefreshIfNeeded(context.Background(), 1, "google"); err != nil {
		// should be nil (no-op)
		if err != nil {
			t.Fatalf("expected no error, got %v", err)
		}
	}
}

func TestRefreshIfNeeded_NoTokenStored(t *testing.T) {
	tRepo := newInMemoryTokenRepo()
	a := newFakeAdapter("google")
	svc := &service{adapters: map[string]OAuthProviderAdapter{"google": a}, tokenRepo: tRepo}
	if err := svc.RefreshIfNeeded(context.Background(), 10, "google"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if a.refreshCalls != 0 {
		t.Fatalf("expected 0 refresh calls, got %d", a.refreshCalls)
	}
}

func TestRefreshIfNeeded_NotNearExpiry(t *testing.T) {
	tRepo := newInMemoryTokenRepo()
	a := newFakeAdapter("google")
	svc := &service{adapters: map[string]OAuthProviderAdapter{"google": a}, tokenRepo: tRepo}
	exp := time.Now().Add(30 * time.Minute)
	tRepo.UpsertToken(context.Background(), &model.OAuthToken{UserID: "77", Platform: "google", AccessToken: "at", RefreshToken: "rt", ExpiresAt: &exp, Scopes: "openid"})
	if err := svc.RefreshIfNeeded(context.Background(), 77, "google"); err != nil {
		t.Fatalf("err: %v", err)
	}
	if a.refreshCalls != 0 {
		t.Fatalf("expected 0 refresh attempts for non-expiring token")
	}
}

func TestRefreshIfNeeded_MissingRefreshToken(t *testing.T) {
	tRepo := newInMemoryTokenRepo()
	a := newFakeAdapter("google")
	svc := &service{adapters: map[string]OAuthProviderAdapter{"google": a}, tokenRepo: tRepo}
	exp := time.Now().Add(2 * time.Minute)
	tRepo.UpsertToken(context.Background(), &model.OAuthToken{UserID: "55", Platform: "google", AccessToken: "at", RefreshToken: "", ExpiresAt: &exp, Scopes: "openid"})
	if err := svc.RefreshIfNeeded(context.Background(), 55, "google"); err != nil {
		t.Fatalf("err: %v", err)
	}
	if a.refreshCalls != 0 {
		t.Fatalf("expected 0 refresh attempts because missing refresh token")
	}
}

func TestRefreshIfNeeded_PerformsRefresh(t *testing.T) {
	tRepo := newInMemoryTokenRepo()
	a := newFakeAdapter("google")
	newExp := time.Now().Add(60 * time.Minute)
	a.refreshResult = &model.OAuthToken{AccessToken: "new-at", RefreshToken: "new-rt", ExpiresAt: &newExp, Scopes: "openid profile"}
	svc := &service{adapters: map[string]OAuthProviderAdapter{"google": a}, tokenRepo: tRepo}
	exp := time.Now().Add(2 * time.Minute)
	tRepo.UpsertToken(context.Background(), &model.OAuthToken{UserID: "42", Platform: "google", AccessToken: "old-at", RefreshToken: "old-rt", ExpiresAt: &exp, Scopes: "openid"})
	if err := svc.RefreshIfNeeded(context.Background(), 42, "google"); err != nil {
		t.Fatalf("err: %v", err)
	}
	if a.refreshCalls != 1 {
		t.Fatalf("expected 1 refresh call got %d", a.refreshCalls)
	}
	stored := tRepo.Last()
	if stored.AccessToken != "new-at" || stored.RefreshToken != "new-rt" {
		t.Fatalf("token not updated: %+v", stored)
	}
	if stored.ExpiresAt == nil || stored.ExpiresAt.Unix() != newExp.Unix() {
		t.Fatalf("expiry not updated")
	}
	if stored.Scopes != "openid profile" {
		t.Fatalf("scopes not updated: %s", stored.Scopes)
	}
}

func TestRefreshIfNeeded_AdapterError(t *testing.T) {
	tRepo := newInMemoryTokenRepo()
	a := newFakeAdapter("google")
	a.refreshErr = errors.New("refresh failed")
	svc := &service{adapters: map[string]OAuthProviderAdapter{"google": a}, tokenRepo: tRepo}
	exp := time.Now().Add(1 * time.Minute)
	tRepo.UpsertToken(context.Background(), &model.OAuthToken{UserID: "88", Platform: "google", AccessToken: "at", RefreshToken: "rt", ExpiresAt: &exp})
	err := svc.RefreshIfNeeded(context.Background(), 88, "google")
	if err == nil {
		t.Fatalf("expected error from adapter")
	}
	if a.refreshCalls != 1 {
		t.Fatalf("expected 1 refresh attempt")
	}
}

// --- User linking tests (explicit UserID in state) ---

func TestHandleCallback_ExplicitUserIDLinking(t *testing.T) {
	// Setup repos and seed existing user (no identity yet)
	identRepo := newInMemoryIdentityRepo()
	userRepo := newInMemoryUserRepo()
	existing := model.User{UserName: "existing@example.com", Name: "Existing User", Password: "pw"}
	if err := userRepo.CreateUser(context.Background(), existing); err != nil {
		t.Fatalf("failed to seed user: %v", err)
	}
	refetched, _ := userRepo.GetByUserName(context.Background(), "existing@example.com")
	uid := refetched.ID

	// Adapter returns different email (simulate provider) but we expect linking to existing user by explicit state.UserID
	adapter := newFakeAdapter("google")
	adapter.authResult = &AuthResult{Provider: "google", ProviderUserID: "prov123", Email: "newemail@example.com", DisplayName: "New Name", Scopes: []string{"openid"}, AccessToken: "at123", RefreshToken: "rt123", ExpiresAtUnix: time.Now().Add(1 * time.Hour).Unix()}

	svc := &service{adapters: map[string]OAuthProviderAdapter{"google": adapter}, identityRepo: identRepo, userRepo: userRepo, tokenRepo: newInMemoryTokenRepo(), stateSecret: []byte("state-secret"), stateTTL: time.Minute, jwtSecretKey: "jwt-secret", jwtTTL: time.Hour}

	// Build state with explicit UserID
	rs := rawState{Nonce: "n", Provider: "google", UserID: &uid, Capabilities: []Capability{"profile_basic"}, IssuedAtUnix: time.Now().Unix(), ExpiresAtUnix: time.Now().Add(1 * time.Minute).Unix()}
	signed, err := SignState([]byte("state-secret"), rs)
	if err != nil {
		t.Fatalf("sign state: %v", err)
	}

	resp, err := svc.HandleCallback(context.Background(), CallbackRequest{Provider: "google", State: signed, Code: "code"})
	if err != nil {
		t.Fatalf("HandleCallback error: %v", err)
	}
	if resp.UserID != uid {
		t.Fatalf("expected existing user id %d got %d", uid, resp.UserID)
	}
	if !resp.Linked {
		t.Fatalf("expected identity linked")
	}
	if resp.NewUser {
		t.Fatalf("should not be marked new user")
	}

	// Ensure identity stored for provider
	ident, err := identRepo.FindByProviderUser("google", "prov123")
	if err != nil {
		t.Fatalf("identity not stored: %v", err)
	}
	if ident.UserID != uid {
		t.Fatalf("identity user mismatch: %d", ident.UserID)
	}
}

func TestHandleCallback_IdentityAttributeUpdate(t *testing.T) {
	identRepo := newInMemoryIdentityRepo()
	userRepo := newInMemoryUserRepo()
	// Seed user and existing identity with old attributes
	baseUser := model.User{UserName: "attr@example.com", Name: "Attr User", Password: "pw"}
	if err := userRepo.CreateUser(context.Background(), baseUser); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	ref, _ := userRepo.GetByUserName(context.Background(), "attr@example.com")
	oldDisplay := "Old Name"
	oldAvatar := "https://old/avatar.png"
	if err := identRepo.Upsert(&UserIdentity{UserID: ref.ID, Provider: "google", ProviderUserID: "prov456", DisplayName: &oldDisplay, AvatarURL: &oldAvatar}); err != nil {
		t.Fatalf("seed identity: %v", err)
	}

	adapter := newFakeAdapter("google")
	adapter.authResult = &AuthResult{Provider: "google", ProviderUserID: "prov456", Email: "attr@example.com", DisplayName: "New Display", AvatarURL: "https://new/avatar2.png", Scopes: []string{"openid"}, AccessToken: "atZ", RefreshToken: "rtZ", ExpiresAtUnix: time.Now().Add(30 * time.Minute).Unix()}

	svc := &service{adapters: map[string]OAuthProviderAdapter{"google": adapter}, identityRepo: identRepo, userRepo: userRepo, tokenRepo: newInMemoryTokenRepo(), stateSecret: []byte("state-secret"), stateTTL: time.Minute, jwtSecretKey: "jwt-secret", jwtTTL: time.Hour}
	// State without explicit user (should resolve by identity/provider user id path)
	rs := rawState{Nonce: "n2", Provider: "google", Capabilities: []Capability{"profile_basic"}, IssuedAtUnix: time.Now().Unix(), ExpiresAtUnix: time.Now().Add(1 * time.Minute).Unix()}
	signed, err := SignState([]byte("state-secret"), rs)
	if err != nil {
		t.Fatalf("sign state: %v", err)
	}

	_, err = svc.HandleCallback(context.Background(), CallbackRequest{Provider: "google", State: signed, Code: "code"})
	if err != nil {
		t.Fatalf("HandleCallback error: %v", err)
	}

	updated, err := identRepo.FindByProviderUser("google", "prov456")
	if err != nil {
		t.Fatalf("identity fetch: %v", err)
	}
	if updated.DisplayName == nil || *updated.DisplayName != "New Display" {
		t.Fatalf("display name not updated: %+v", updated.DisplayName)
	}
	if updated.AvatarURL == nil || *updated.AvatarURL != "https://new/avatar2.png" {
		t.Fatalf("avatar not updated: %+v", updated.AvatarURL)
	}
}
