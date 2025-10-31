package oauth

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"my-project/domain/model"
	"my-project/domain/repository"
	"my-project/infrastructure/clients/youtube"
	"my-project/infrastructure/configuration"
	"my-project/infrastructure/logger"
	"my-project/infrastructure/utils"

	"github.com/google/uuid"
)

var (
	ErrProviderUnknown = errors.New("oauth: unknown provider")
)

type TokenRepository interface { // minimal token store abstraction
	UpsertToken(ctx context.Context, t *model.OAuthToken) error
	GetToken(ctx context.Context, userID, platform string) (*model.OAuthToken, error)
}

type service struct {
	adapters     map[string]OAuthProviderAdapter
	identityRepo IdentityRepository
	userRepo     repository.IUser
	tokenRepo    TokenRepository
	// Optional YouTube account repository (enables automatic YouTubeAccount provisioning).
	youtubeRepo  repository.IYouTubeAccountRepository
	stateSecret  []byte
	stateTTL     time.Duration
	jwtSecretKey string
	jwtTTL       time.Duration
}

// NewOAuthService constructs the orchestration service.
func NewOAuthService(stateSecret []byte, stateTTL time.Duration, jwtSecretKey string, jwtTTL time.Duration, identityRepo IdentityRepository, userRepo repository.IUser, tokenRepo TokenRepository, adapters ...OAuthProviderAdapter) OAuthService {
	m := make(map[string]OAuthProviderAdapter)
	for _, a := range adapters {
		m[a.Name()] = a
	}
	return &service{adapters: m, identityRepo: identityRepo, userRepo: userRepo, tokenRepo: tokenRepo, stateSecret: stateSecret, stateTTL: stateTTL, jwtSecretKey: jwtSecretKey, jwtTTL: jwtTTL}
}

// NewOAuthServiceWithYouTube augments the base constructor with a YouTube account repository.
// Existing tests and callers can continue using NewOAuthService (youtubeRepo=nil) without change.
func NewOAuthServiceWithYouTube(stateSecret []byte, stateTTL time.Duration, jwtSecretKey string, jwtTTL time.Duration, identityRepo IdentityRepository, userRepo repository.IUser, tokenRepo TokenRepository, youtubeRepo repository.IYouTubeAccountRepository, adapters ...OAuthProviderAdapter) OAuthService {
	m := make(map[string]OAuthProviderAdapter)
	for _, a := range adapters {
		m[a.Name()] = a
	}
	return &service{adapters: m, identityRepo: identityRepo, userRepo: userRepo, tokenRepo: tokenRepo, youtubeRepo: youtubeRepo, stateSecret: stateSecret, stateTTL: stateTTL, jwtSecretKey: jwtSecretKey, jwtTTL: jwtTTL}
}

func (s *service) GetProviders(ctx context.Context) ([]ProviderInfo, error) {
	out := make([]ProviderInfo, 0, len(s.adapters))
	for name, a := range s.adapters {
		out = append(out, ProviderInfo{Name: name, Capabilities: a.Capabilities(), Enabled: true})
	}
	return out, nil
}

func (s *service) GenerateAuthURL(ctx context.Context, req GenerateAuthURLRequest) (*GenerateAuthURLResponse, error) {
	// Normalize RedirectAfter if it's a relative path and a frontend base is configured
	if req.RedirectAfter != "" && !strings.HasPrefix(req.RedirectAfter, "http://") && !strings.HasPrefix(req.RedirectAfter, "https://") {
		if strings.HasPrefix(req.RedirectAfter, "/") {
			if base := strings.TrimRight(os.Getenv("OAUTH_FRONTEND_BASE"), "/"); base != "" {
				req.RedirectAfter = base + req.RedirectAfter
			}
		}
	}
	// If a YouTube accounts repository is configured and the caller didn't ask for any
	// YouTube capability, auto-include a minimal YouTube capability so the callback can
	// provision/update a YouTubeAccount for the user. Ensure basic profile is requested too.
	if s.youtubeRepo != nil && strings.EqualFold(req.Provider, "google") {
		hasYT := false
		hasProfile := false
		for _, c := range req.Capabilities {
			if strings.HasPrefix(string(c), "youtube_") {
				hasYT = true
			}
			if c == CapabilityProfileBasic {
				hasProfile = true
			}
		}
		if !hasYT {
			// Default to read-only which is sufficient to discover channel and persist account
			req.Capabilities = append(req.Capabilities, CapabilityYouTubeRead)
			if !hasProfile {
				req.Capabilities = append(req.Capabilities, CapabilityProfileBasic)
			}
			logger.GetLogger().WithFields(map[string]interface{}{"provider": req.Provider}).Info("oauth_generate_url_auto_include_youtube_read")
		}
	}
	a, ok := s.adapters[req.Provider]
	if !ok {
		logger.GetLogger().WithFields(map[string]interface{}{"provider": req.Provider}).Warn("oauth_generate_url_unknown_provider")
		return nil, ErrProviderUnknown
	}
	nonce := randomNonce(16)
	now := time.Now().Unix()
	rs := rawState{Nonce: nonce, Provider: req.Provider, UserID: req.UserID, Capabilities: req.Capabilities, RedirectAfter: req.RedirectAfter, IssuedAtUnix: now, ExpiresAtUnix: now + int64(s.stateTTL.Seconds())}
	stateStr, err := SignState(s.stateSecret, rs)
	if err != nil {
		logger.GetLogger().WithError(err).Error("oauth_state_sign_failed")
		return nil, err
	}
	url, err := a.BuildAuthURL(ctx, BuildAuthURLRequest{UserID: req.UserID, Capabilities: req.Capabilities, RedirectAfter: req.RedirectAfter, Prompt: req.Prompt}, stateStr)
	if err != nil {
		logger.GetLogger().WithError(err).WithField("provider", req.Provider).Error("oauth_build_auth_url_failed")
		return nil, err
	}
	logger.GetLogger().WithFields(map[string]interface{}{"provider": req.Provider, "nonce": nonce, "redirect_after": req.RedirectAfter, "cap_count": len(req.Capabilities)}).Info("oauth_generate_url_success")
	return &GenerateAuthURLResponse{Provider: req.Provider, URL: url, State: stateStr, Expires: rs.ExpiresAtUnix}, nil
}

func (s *service) HandleCallback(ctx context.Context, req CallbackRequest) (*AuthResponse, error) {
	// Verify state first (so we can infer provider if not explicitly supplied)
	vs, err := VerifyState(s.stateSecret, req.State)
	if err != nil {
		logger.GetLogger().WithError(err).Warn("oauth_state_verify_failed")
		return nil, err
	}
	// If caller did not pass provider param, use provider encoded in state
	if req.Provider == "" {
		req.Provider = vs.Provider
	}
	a, ok := s.adapters[req.Provider]
	if !ok {
		logger.GetLogger().WithField("provider", req.Provider).Warn("oauth_callback_unknown_provider")
		return nil, ErrProviderUnknown
	}
	if vs.Provider != req.Provider {
		logger.GetLogger().WithFields(map[string]interface{}{"state_provider": vs.Provider, "query_provider": req.Provider}).Warn("oauth_provider_mismatch")
		return nil, fmt.Errorf("provider mismatch in state")
	}
	// Exchange & normalize provider auth result
	authResult, err := a.HandleCallback(ctx, req, vs)
	if err != nil {
		logger.GetLogger().WithError(err).WithField("provider", req.Provider).Error("oauth_adapter_callback_failed")
		return nil, err
	}
	if authResult == nil || authResult.ProviderUserID == "" {
		logger.GetLogger().WithField("provider", req.Provider).Error("oauth_empty_auth_result")
		return nil, errors.New("empty_auth_result")
	}

	emailLower := strings.ToLower(authResult.Email)
	var user model.User
	var userFound bool
	var newUser bool

	// 1. If explicit UserID present in state (linking existing account)
	if vs.UserID != nil {
		existing, err := s.userRepo.GetById(ctx, int(*vs.UserID))
		if err == nil && existing.ID != 0 {
			user = existing
			userFound = true
		}
	}
	// 2. If no explicit user, look for existing identity by (provider, provider_user_id)
	if !userFound {
		if foundIdent, _ := s.identityRepo.FindByProviderUser(req.Provider, authResult.ProviderUserID); foundIdent != nil && foundIdent.UserID != 0 {
			existing, err := s.userRepo.GetById(ctx, int(foundIdent.UserID))
			if err == nil && existing.ID != 0 {
				user = existing
				userFound = true
			}
		}
	}
	// 3. If still not found and email provided, attempt lookup by username==email (legacy approach)
	if !userFound && emailLower != "" {
		existing, err := s.userRepo.GetByUserName(ctx, emailLower)
		if err == nil && existing.ID != 0 {
			user = existing
			userFound = true
		}
	}
	// 4. Create user if still not found
	if !userFound {
		// Deterministic placeholder password hash (MD5(providerUserID+email)) for legacy scheme
		raw := authResult.ProviderUserID + emailLower
		hashed := fmt.Sprintf("%x", md5.Sum([]byte(raw)))
		user = model.User{UserName: emailLower, Name: authResult.DisplayName, Password: hashed}
		if createErr := s.userRepo.CreateUser(ctx, user); createErr != nil {
			logger.GetLogger().WithError(createErr).Error("oauth_user_create_failed")
			return nil, fmt.Errorf("user_create_failed: %w", createErr)
		}
		// refetch to get ID
		refetched, err := s.userRepo.GetByUserName(ctx, emailLower)
		if err == nil && refetched.ID != 0 {
			user = refetched
		}
		newUser = true
		logger.GetLogger().WithFields(map[string]interface{}{"provider": req.Provider, "user_id": user.ID, "provider_user_id": authResult.ProviderUserID}).Info("oauth_new_user_created")
	}

	// 5. Upsert identity record
	linked := false
	ident := &UserIdentity{
		UserID:         user.ID,
		Provider:       req.Provider,
		ProviderUserID: authResult.ProviderUserID,
	}
	if emailLower != "" {
		ident.Email = &emailLower
	}
	if authResult.DisplayName != "" {
		dn := authResult.DisplayName
		ident.DisplayName = &dn
	}
	if authResult.AvatarURL != "" {
		av := authResult.AvatarURL
		ident.AvatarURL = &av
	}
	ident.RawProfile = authResult.RawProfile
	if err := s.identityRepo.Upsert(ident); err == nil {
		linked = true
		logger.GetLogger().WithFields(map[string]interface{}{"provider": req.Provider, "user_id": user.ID, "identity_provider_user_id": authResult.ProviderUserID}).Info("oauth_identity_upserted")
	} else {
		logger.GetLogger().WithError(err).WithFields(map[string]interface{}{"provider": req.Provider, "user_id": user.ID}).Warn("oauth_identity_upsert_failed")
	}

	// 6. Persist token (best effort; non-fatal on error)
	if s.tokenRepo != nil && authResult.AccessToken != "" {
		var expiresAt *time.Time
		if authResult.ExpiresAtUnix > 0 {
			t := time.Unix(authResult.ExpiresAtUnix, 0)
			expiresAt = &t
		}
		scopesJoined := strings.Join(authResult.Scopes, " ")
		tok := &model.OAuthToken{UserID: fmt.Sprint(user.ID), Platform: req.Provider, AccessToken: authResult.AccessToken, RefreshToken: authResult.RefreshToken, ExpiresAt: expiresAt, Scopes: scopesJoined, TokenType: nil}
		if err := s.tokenRepo.UpsertToken(ctx, tok); err != nil {
			logger.GetLogger().WithError(err).WithFields(map[string]interface{}{"provider": req.Provider, "user_id": user.ID}).Warn("oauth_token_upsert_failed")
		} else {
			logger.GetLogger().WithFields(map[string]interface{}{"provider": req.Provider, "user_id": user.ID, "has_refresh": authResult.RefreshToken != "", "scopes_len": len(authResult.Scopes)}).Debug("oauth_token_upsert_success")
		}
	}

	// 7. Issue JWT
	expiration := time.Now().Add(s.jwtTTL)
	claims := map[string]interface{}{"user_name": user.UserName, "exp": expiration.Unix(), "iss": fmt.Sprint(user.ID)}
	tokenStr, err := utils.GenerateToken(claims, s.jwtSecretKey)
	if err != nil {
		logger.GetLogger().WithError(err).Error("oauth_jwt_issue_failed")
		return nil, fmt.Errorf("jwt_issue_failed: %w", err)
	}

	// 8. Determine capabilities (union of requested + from scopes)
	capsSet := map[Capability]struct{}{}
	for _, c := range vs.Capabilities {
		capsSet[c] = struct{}{}
	}
	for _, c := range a.MapScopesToCapabilities(authResult.Scopes) {
		capsSet[c] = struct{}{}
	}
	caps := make([]Capability, 0, len(capsSet))
	for k := range capsSet {
		caps = append(caps, k)
	}

	logger.GetLogger().WithFields(map[string]interface{}{"provider": req.Provider, "user_id": user.ID, "new": newUser, "linked": linked, "caps": len(caps)}).Info("oauth_callback_success")

	// 9. Optional: Auto-provision / update YouTubeAccount when YouTube capabilities are present.
	// This bridges unified OAuth with the existing multi-account YouTube repository so that
	// front-end calls to /api/youtube/account* see an account immediately after OAuth.
	if s.youtubeRepo != nil && authResult.AccessToken != "" {
		hasYTCap := false
		for _, c := range caps {
			if strings.HasPrefix(string(c), "youtube_") {
				hasYTCap = true
				break
			}
		}
		if hasYTCap {
			userIDStr := fmt.Sprint(user.ID)
			// Load accounts to find an existing record for this owner email, else fallback to active/new.
			existingActive, _ := s.youtubeRepo.GetActiveByUserID(ctx, userIDStr)
			var matchByEmail *model.YouTubeAccount
			if emailLower != "" {
				if found, _ := s.youtubeRepo.FindByOwnerEmail(ctx, userIDStr, emailLower); found != nil {
					matchByEmail = found
				}
			}
			now := time.Now()
			// Helper to optionally discover channel details (id/title) using the fresh tokens.
			discoverChannel := func(acc *model.YouTubeAccount) {
				cfg, cfgErr := configuration.GetYouTubeConfig()
				if cfgErr != nil || cfg == nil {
					return
				}
				yc := &youtube.Config{ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret, RedirectURL: cfg.RedirectURL, AccessToken: acc.AccessToken, RefreshToken: acc.RefreshToken, ChannelID: acc.ChannelID}
				repo, err := youtube.NewYouTubeClient(ctx, yc)
				if err != nil {
					return
				}
				if cl, ok := repo.(*youtube.Client); ok {
					if ch, err := cl.GetMyChannel(ctx); err == nil && ch != nil {
						if acc.ChannelID == "" {
							acc.ChannelID = ch.ID
						}
						if acc.ChannelTitle == "" {
							acc.ChannelTitle = ch.Title
						}
					}
				}
			}
			if matchByEmail != nil {
				// Update the matching account for this email
				updated := false
				if authResult.AccessToken != "" && matchByEmail.AccessToken != authResult.AccessToken {
					matchByEmail.AccessToken = authResult.AccessToken
					updated = true
				}
				if authResult.RefreshToken != "" && authResult.RefreshToken != matchByEmail.RefreshToken {
					matchByEmail.RefreshToken = authResult.RefreshToken
					updated = true
				}
				if authResult.ExpiresAtUnix > 0 {
					exp := time.Unix(authResult.ExpiresAtUnix, 0)
					if matchByEmail.TokenExpiry.IsZero() || !matchByEmail.TokenExpiry.Equal(exp) {
						matchByEmail.TokenExpiry = exp
						updated = true
					}
				}
				// Merge scopes
				if len(authResult.Scopes) > 0 {
					scopeSet := map[string]struct{}{}
					for _, s := range matchByEmail.Scopes {
						scopeSet[s] = struct{}{}
					}
					added := false
					for _, ns := range authResult.Scopes {
						if _, ok := scopeSet[ns]; !ok {
							scopeSet[ns] = struct{}{}
							added = true
						}
					}
					if added {
						merged := make([]string, 0, len(scopeSet))
						for k := range scopeSet {
							merged = append(merged, k)
						}
						matchByEmail.Scopes = merged
						updated = true
					}
				}
				// Ensure normalized owner email
				if emailLower != "" && matchByEmail.OwnerEmail != emailLower {
					matchByEmail.OwnerEmail = emailLower
					updated = true
				}
				// Attempt to discover channel info (fills if empty)
				discoverChannel(matchByEmail)
				if updated {
					matchByEmail.UpdatedAt = now
					if err := s.youtubeRepo.UpdateAccount(ctx, matchByEmail); err != nil {
						logger.GetLogger().WithError(err).WithFields(map[string]interface{}{"user_id": user.ID}).Warn("oauth_youtube_account_update_by_email_failed")
					} else {
						logger.GetLogger().WithFields(map[string]interface{}{"user_id": user.ID, "account_id": matchByEmail.AccountID}).Info("oauth_youtube_account_updated_by_email")
					}
				}
			} else if existingActive == nil {
				// Create a new active account for first-time provisioning.
				var expiry time.Time
				if authResult.ExpiresAtUnix > 0 {
					expiry = time.Unix(authResult.ExpiresAtUnix, 0)
				}
				acc := &model.YouTubeAccount{
					AccountID:    uuid.NewString(),
					UserID:       userIDStr,
					AccessToken:  authResult.AccessToken,
					RefreshToken: authResult.RefreshToken,
					TokenExpiry:  expiry,
					Scopes:       authResult.Scopes,
					CreatedAt:    now,
					UpdatedAt:    now,
					IsActive:     true,
				}
				// Capture owner email when available
				if emailLower != "" {
					acc.OwnerEmail = emailLower
				}
				// Try to discover channel id/title immediately
				discoverChannel(acc)
				if err := s.youtubeRepo.CreateAccount(ctx, acc); err != nil {
					// If we hit the partial unique constraint (only one active per user),
					// fall back to updating the existing active account instead of failing the flow.
					errStr := strings.ToLower(err.Error())
					if strings.Contains(errStr, "duplicate key value") || strings.Contains(errStr, "ux_youtube_accounts_user_active") {
						logger.GetLogger().WithError(err).WithFields(map[string]interface{}{"user_id": user.ID}).Warn("oauth_youtube_account_create_conflict_active")
						if ea, _ := s.youtubeRepo.GetActiveByUserID(ctx, userIDStr); ea != nil {
							// Only update the existing active account if it belongs to the same owner email (or has no owner yet).
							sameOwner := (emailLower != "" && strings.EqualFold(ea.OwnerEmail, emailLower)) || ea.OwnerEmail == ""
							if sameOwner {
								updated := false
								if authResult.AccessToken != "" && ea.AccessToken != authResult.AccessToken {
									ea.AccessToken = authResult.AccessToken
									updated = true
								}
								if authResult.RefreshToken != "" && authResult.RefreshToken != ea.RefreshToken {
									ea.RefreshToken = authResult.RefreshToken
									updated = true
								}
								if authResult.ExpiresAtUnix > 0 {
									exp := time.Unix(authResult.ExpiresAtUnix, 0)
									if ea.TokenExpiry.IsZero() || !ea.TokenExpiry.Equal(exp) {
										ea.TokenExpiry = exp
										updated = true
									}
								}
								// Update owner email if present (backfill or correct casing)
								if emailLower != "" && ea.OwnerEmail != emailLower {
									ea.OwnerEmail = emailLower
									updated = true
								}
								// Merge scopes (union)
								if len(authResult.Scopes) > 0 {
									scopeSet := map[string]struct{}{}
									for _, s := range ea.Scopes {
										scopeSet[s] = struct{}{}
									}
									added := false
									for _, ns := range authResult.Scopes {
										if _, ok := scopeSet[ns]; !ok {
											scopeSet[ns] = struct{}{}
											added = true
										}
									}
									if added {
										merged := make([]string, 0, len(scopeSet))
										for k := range scopeSet {
											merged = append(merged, k)
										}
										ea.Scopes = merged
										updated = true
									}
								}
								if updated {
									ea.UpdatedAt = now
									if err2 := s.youtubeRepo.UpdateAccount(ctx, ea); err2 != nil {
										logger.GetLogger().WithError(err2).WithFields(map[string]interface{}{"user_id": user.ID}).Warn("oauth_youtube_account_update_failed_after_conflict")
									} else {
										logger.GetLogger().WithFields(map[string]interface{}{"user_id": user.ID, "account_id": ea.AccountID}).Info("oauth_youtube_account_updated_after_conflict")
									}
								}
							} else {
								// Different email than current active: create a new INACTIVE account instead of overwriting active.
								acc.IsActive = false
								if err2 := s.youtubeRepo.CreateAccount(ctx, acc); err2 != nil {
									logger.GetLogger().WithError(err2).WithFields(map[string]interface{}{"user_id": user.ID}).Warn("oauth_youtube_account_create_failed_inactive_conflict")
								} else {
									logger.GetLogger().WithFields(map[string]interface{}{"user_id": user.ID, "account_id": acc.AccountID}).Info("oauth_youtube_account_created_inactive_conflict_new_email")
								}
							}
						} else {
							// As a last resort, insert as inactive to avoid blocking auth flow
							acc.IsActive = false
							if err2 := s.youtubeRepo.CreateAccount(ctx, acc); err2 != nil {
								logger.GetLogger().WithError(err2).WithFields(map[string]interface{}{"user_id": user.ID}).Warn("oauth_youtube_account_create_failed_inactive")
							} else {
								logger.GetLogger().WithFields(map[string]interface{}{"user_id": user.ID, "account_id": acc.AccountID}).Info("oauth_youtube_account_created_inactive")
							}
						}
					} else {
						logger.GetLogger().WithError(err).WithFields(map[string]interface{}{"user_id": user.ID}).Warn("oauth_youtube_account_create_failed")
					}
				} else {
					logger.GetLogger().WithFields(map[string]interface{}{"user_id": user.ID, "account_id": acc.AccountID}).Info("oauth_youtube_account_created")
				}
			} else {
				// No email match and there is already an active account.
				// Do NOT overwrite the active account's tokens with a different email.
				// Instead, create a new INACTIVE account for this email.
				if emailLower != "" {
					var expiry time.Time
					if authResult.ExpiresAtUnix > 0 {
						expiry = time.Unix(authResult.ExpiresAtUnix, 0)
					}
					acc := &model.YouTubeAccount{
						AccountID:    uuid.NewString(),
						UserID:       userIDStr,
						AccessToken:  authResult.AccessToken,
						RefreshToken: authResult.RefreshToken,
						TokenExpiry:  expiry,
						Scopes:       authResult.Scopes,
						CreatedAt:    now,
						UpdatedAt:    now,
						IsActive:     false,
						OwnerEmail:   emailLower,
					}
					// Discover channel for the new record
					discoverChannel(acc)
					if err := s.youtubeRepo.CreateAccount(ctx, acc); err != nil {
						logger.GetLogger().WithError(err).WithFields(map[string]interface{}{"user_id": user.ID}).Warn("oauth_youtube_account_create_inactive_failed")
					} else {
						logger.GetLogger().WithFields(map[string]interface{}{"user_id": user.ID, "account_id": acc.AccountID}).Info("oauth_youtube_account_created_inactive_new_email")
					}
				}
			}
		}
	}
	redirectAfter := vs.RedirectAfter
	if redirectAfter != "" && !strings.HasPrefix(redirectAfter, "http://") && !strings.HasPrefix(redirectAfter, "https://") {
		if strings.HasPrefix(redirectAfter, "/") {
			if base := strings.TrimRight(os.Getenv("OAUTH_FRONTEND_BASE"), "/"); base != "" {
				redirectAfter = base + redirectAfter
			}
		}
	}
	return &AuthResponse{UserID: user.ID, JWT: tokenStr, NewUser: newUser, Linked: linked, Provider: req.Provider, Capabilities: caps, RedirectAfter: redirectAfter}, nil
}

func (s *service) RefreshIfNeeded(ctx context.Context, userID int64, provider string) error {
	// No token repo configured: nothing to do
	if s.tokenRepo == nil {
		return nil
	}
	// Provider adapter required (even if current adapter's RefreshToken may be a stub)
	a, ok := s.adapters[provider]
	if !ok {
		return ErrProviderUnknown
	}
	// Load existing token; swallow not found errors (treat as no-op)
	mtok, err := s.tokenRepo.GetToken(ctx, fmt.Sprint(userID), provider)
	if err != nil || mtok == nil {
		return nil
	}
	// If no expiry recorded we cannot determine staleness -> assume fine
	if mtok.ExpiresAt == nil {
		return nil
	}
	// If token not expiring within threshold window, skip refresh
	const threshold = 5 * time.Minute
	if time.Until(*mtok.ExpiresAt) > threshold {
		return nil
	}
	// Need a refresh token to proceed
	if mtok.RefreshToken == "" {
		return nil
	}
	// Pass a shallow copy of the existing token to the adapter so it can choose what to modify.
	copyTok := *mtok
	refreshed, err := a.RefreshToken(ctx, &copyTok)
	if err != nil || refreshed == nil {
		if err != nil {
			logger.GetLogger().WithError(err).WithFields(map[string]interface{}{"provider": provider, "user_id": userID}).Warn("oauth_refresh_failed")
		}
		return err
	}
	// Build updated token preserving existing fields when adapter left them empty
	update := &model.OAuthToken{
		UserID:      mtok.UserID,
		Platform:    provider,
		AccessToken: mtok.AccessToken,
		// Copy existing values first
		RefreshToken: mtok.RefreshToken,
		ExpiresAt:    mtok.ExpiresAt,
		Scopes:       mtok.Scopes,
		PageID:       mtok.PageID,
		PageName:     mtok.PageName,
		TokenType:    mtok.TokenType,
		CreatedAt:    mtok.CreatedAt,
	}
	if refreshed.AccessToken != "" {
		update.AccessToken = refreshed.AccessToken
	}
	if refreshed.RefreshToken != "" {
		update.RefreshToken = refreshed.RefreshToken
	}
	if refreshed.ExpiresAt != nil {
		update.ExpiresAt = refreshed.ExpiresAt
	}
	if refreshed.Scopes != "" {
		update.Scopes = refreshed.Scopes
	}
	if err := s.tokenRepo.UpsertToken(ctx, update); err != nil {
		logger.GetLogger().WithError(err).WithFields(map[string]interface{}{"provider": provider, "user_id": userID}).Warn("oauth_refresh_upsert_failed")
	} else {
		logger.GetLogger().WithFields(map[string]interface{}{"provider": provider, "user_id": userID}).Info("oauth_refresh_success")
	}
	return nil
}
func (s *service) GetUserIdentities(ctx context.Context, userID int64) ([]UserIdentity, error) {
	return nil, nil
}
func (s *service) UnlinkIdentity(ctx context.Context, userID int64, provider string) error {
	return errors.New("not implemented")
}

func randomNonce(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}
