package oauth

import (
	"context"
	"my-project/domain/model"
	"strings"
	"testing"
	"time"
)

func TestSignVerifyState_RoundTrip(t *testing.T) {
	secret := []byte("test-secret")
	now := time.Now().Unix()
	rs := rawState{Nonce: "abc", Provider: "google", UserID: nil, Capabilities: []Capability{"profile_basic"}, RedirectAfter: "/done", IssuedAtUnix: now, ExpiresAtUnix: now + 600}
	s, err := SignState(secret, rs)
	if err != nil {
		t.Fatalf("sign error: %v", err)
	}
	vs, err := VerifyState(secret, s)
	if err != nil {
		t.Fatalf("verify error: %v", err)
	}
	if vs.Provider != rs.Provider || vs.Nonce != rs.Nonce {
		t.Fatalf("mismatch: %+v vs %+v", vs, rs)
	}
	if len(vs.Capabilities) != 1 || vs.Capabilities[0] != "profile_basic" {
		t.Fatalf("capabilities mismatch: %+v", vs.Capabilities)
	}
}

func TestVerifyState_Expired(t *testing.T) {
	secret := []byte("test-secret")
	now := time.Now().Unix()
	rs := rawState{Nonce: "old", Provider: "google", IssuedAtUnix: now - 120, ExpiresAtUnix: now - 60}
	s, err := SignState(secret, rs)
	if err != nil {
		t.Fatalf("sign error: %v", err)
	}
	if _, err := VerifyState(secret, s); err == nil {
		t.Fatalf("expected expiry error")
	}
}

func TestService_GenerateAuthURL(t *testing.T) {
	secret := []byte("state-secret")
	jwtSecret := "jwt-secret"
	identRepo := newInMemoryIdentityRepo()
	userRepo := newInMemoryUserRepo()
	tokenRepo := newInMemoryTokenRepo()
	adapter := newFakeAdapter("google")
	svc := NewOAuthService(secret, 5*time.Minute, jwtSecret, 10*time.Minute, identRepo, userRepo, tokenRepo, adapter)

	ctx := context.Background()
	resp, err := svc.GenerateAuthURL(ctx, GenerateAuthURLRequest{Provider: "google", Capabilities: []Capability{"profile_basic"}, RedirectAfter: "/done"})
	if err != nil {
		t.Fatalf("GenerateAuthURL error: %v", err)
	}
	if resp.Provider != "google" {
		t.Fatalf("provider mismatch: %s", resp.Provider)
	}
	if resp.State == "" {
		t.Fatalf("expected state")
	}
	if resp.URL == "" || !strings.Contains(resp.URL, resp.State) {
		t.Fatalf("url missing state: %s", resp.URL)
	}
	if resp.Expires <= time.Now().Unix() {
		t.Fatalf("expires not in future: %d", resp.Expires)
	}
	// verify roundtrip of state for assurance
	if vs, err := VerifyState(secret, resp.State); err != nil {
		t.Fatalf("verify state: %v", err)
	} else if vs.Provider != "google" {
		t.Fatalf("state provider mismatch")
	}
}

func TestService_HandleCallback_NewUser(t *testing.T) {
	secret := []byte("state-secret")
	jwtSecret := "jwt-secret"
	identRepo := newInMemoryIdentityRepo()
	userRepo := newInMemoryUserRepo()
	tokenRepo := newInMemoryTokenRepo()
	adapter := newFakeAdapter("google")
	// Provide deterministic auth result
	adapter.authResult = &AuthResult{Provider: "google", ProviderUserID: "puid-1", Email: "newuser@example.com", DisplayName: "New User", Scopes: []string{"openid"}, AccessToken: "at1", RefreshToken: "rt1", ExpiresAtUnix: time.Now().Add(30 * time.Minute).Unix()}
	svc := NewOAuthService(secret, 5*time.Minute, jwtSecret, 10*time.Minute, identRepo, userRepo, tokenRepo, adapter)

	// create signed state (no user id -> new user path)
	now := time.Now().Unix()
	rs := rawState{Nonce: "n1", Provider: "google", UserID: nil, Capabilities: []Capability{"profile_basic"}, IssuedAtUnix: now, ExpiresAtUnix: now + 300}
	st, err := SignState(secret, rs)
	if err != nil {
		t.Fatalf("sign state: %v", err)
	}

	ctx := context.Background()
	resp, err := svc.HandleCallback(ctx, CallbackRequest{Provider: "google", State: st, Code: "abc"})
	if err != nil {
		t.Fatalf("HandleCallback error: %v", err)
	}
	if !resp.NewUser {
		t.Fatalf("expected NewUser true")
	}
	if !resp.Linked {
		t.Fatalf("expected Linked true")
	}
	if resp.JWT == "" {
		t.Fatalf("expected JWT issued")
	}
	if resp.UserID == 0 {
		t.Fatalf("expected user id")
	}
	// token persisted
	if tokenRepo.Last() == nil || tokenRepo.Last().AccessToken != "at1" {
		t.Fatalf("expected token stored")
	}
	// identity persisted
	iden, _ := identRepo.FindByProviderUser("google", "puid-1")
	if iden == nil || iden.UserID != resp.UserID {
		t.Fatalf("identity not linked")
	}
}

func TestService_HandleCallback_ExistingIdentity(t *testing.T) {
	secret := []byte("state-secret")
	jwtSecret := "jwt-secret"
	identRepo := newInMemoryIdentityRepo()
	userRepo := newInMemoryUserRepo()
	tokenRepo := newInMemoryTokenRepo()
	adapter := newFakeAdapter("google")

	// Seed existing user + identity
	ctx := context.Background()
	_ = userRepo.CreateUser(ctx, model.User{UserName: "old@example.com", Name: "Old"})
	existingUser, _ := userRepo.GetByUserName(ctx, "old@example.com")
	ident := &UserIdentity{UserID: existingUser.ID, Provider: "google", ProviderUserID: "puid-2"}
	_ = identRepo.Upsert(ident)

	adapter.authResult = &AuthResult{Provider: "google", ProviderUserID: "puid-2", Email: "old@example.com", DisplayName: "Old", Scopes: []string{"openid"}, AccessToken: "at2", RefreshToken: "rt2", ExpiresAtUnix: time.Now().Add(30 * time.Minute).Unix()}
	svc := NewOAuthService(secret, 5*time.Minute, jwtSecret, 10*time.Minute, identRepo, userRepo, tokenRepo, adapter)

	now := time.Now().Unix()
	rs := rawState{Nonce: "n2", Provider: "google", UserID: nil, Capabilities: []Capability{"profile_basic"}, IssuedAtUnix: now, ExpiresAtUnix: now + 300}
	st, _ := SignState(secret, rs)

	resp, err := svc.HandleCallback(ctx, CallbackRequest{Provider: "google", State: st, Code: "abc"})
	if err != nil {
		t.Fatalf("HandleCallback error: %v", err)
	}
	if resp.NewUser {
		t.Fatalf("expected NewUser false")
	}
	if !resp.Linked {
		t.Fatalf("expected Linked true")
	}
	if resp.UserID != existingUser.ID {
		t.Fatalf("expected existing user id")
	}
}

func TestService_HandleCallback_ExistingUserByEmail(t *testing.T) {
	secret := []byte("state-secret")
	jwtSecret := "jwt-secret"
	identRepo := newInMemoryIdentityRepo()
	userRepo := newInMemoryUserRepo()
	tokenRepo := newInMemoryTokenRepo()
	adapter := newFakeAdapter("google")
	ctx := context.Background()
	_ = userRepo.CreateUser(ctx, model.User{UserName: "emailonly@example.com", Name: "Email Only"})
	existing, _ := userRepo.GetByUserName(ctx, "emailonly@example.com")

	adapter.authResult = &AuthResult{Provider: "google", ProviderUserID: "puid-3", Email: "emailonly@example.com", DisplayName: "Email Only", Scopes: []string{"openid"}, AccessToken: "at3", RefreshToken: "rt3", ExpiresAtUnix: time.Now().Add(45 * time.Minute).Unix()}
	svc := NewOAuthService(secret, 5*time.Minute, jwtSecret, 10*time.Minute, identRepo, userRepo, tokenRepo, adapter)

	now := time.Now().Unix()
	rs := rawState{Nonce: "n3", Provider: "google", UserID: nil, Capabilities: []Capability{"profile_basic"}, IssuedAtUnix: now, ExpiresAtUnix: now + 300}
	st, _ := SignState(secret, rs)

	resp, err := svc.HandleCallback(ctx, CallbackRequest{Provider: "google", State: st, Code: "abc"})
	if err != nil {
		t.Fatalf("HandleCallback error: %v", err)
	}
	if resp.NewUser {
		t.Fatalf("expected NewUser false")
	}
	if resp.UserID != existing.ID {
		t.Fatalf("expected existing user id")
	}
	// identity should now be created
	if _, err := identRepo.FindByProviderUser("google", "puid-3"); err != nil {
		t.Fatalf("expected identity created")
	}
}

func TestService_HandleCallback_BadStateSignature(t *testing.T) {
	secret := []byte("state-secret")
	jwtSecret := "jwt-secret"
	identRepo := newInMemoryIdentityRepo()
	userRepo := newInMemoryUserRepo()
	tokenRepo := newInMemoryTokenRepo()
	adapter := newFakeAdapter("google")
	svc := NewOAuthService(secret, 5*time.Minute, jwtSecret, 10*time.Minute, identRepo, userRepo, tokenRepo, adapter)

	// forge a state that won't verify (truncated)
	badState := "abc.def"
	ctx := context.Background()
	if _, err := svc.HandleCallback(ctx, CallbackRequest{Provider: "google", State: badState, Code: "x"}); err == nil {
		t.Fatalf("expected error for bad state signature")
	}
}

func TestService_HandleCallback_ProviderMismatch(t *testing.T) {
	secret := []byte("state-secret")
	jwtSecret := "jwt-secret"
	identRepo := newInMemoryIdentityRepo()
	userRepo := newInMemoryUserRepo()
	tokenRepo := newInMemoryTokenRepo()
	adapter := newFakeAdapter("google")
	svc := NewOAuthService(secret, 5*time.Minute, jwtSecret, 10*time.Minute, identRepo, userRepo, tokenRepo, adapter)

	now := time.Now().Unix()
	rs := rawState{Nonce: "nm", Provider: "google", IssuedAtUnix: now, ExpiresAtUnix: now + 300}
	st, _ := SignState(secret, rs)
	ctx := context.Background()
	if _, err := svc.HandleCallback(ctx, CallbackRequest{Provider: "facebook", State: st, Code: "x"}); err == nil {
		t.Fatalf("expected provider mismatch error")
	}
}
