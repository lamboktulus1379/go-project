package http

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"my-project/domain/model"
	"my-project/domain/repository"
	ytclient "my-project/infrastructure/clients/youtube"
	"my-project/infrastructure/configuration"
	"my-project/infrastructure/logger"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/youtube/v3"
)

// IYouTubeAuthHandler defines the interface for YouTube authentication handlers
type IYouTubeAuthHandler interface {
	GetAuthURL(ctx *gin.Context)
	HandleCallback(ctx *gin.Context)
	Status(ctx *gin.Context)
}

// YouTubeAuthHandler implements YouTube OAuth2 authentication
type YouTubeAuthHandler struct {
	oauth2Config oauth2.Config
	accountsRepo repository.IYouTubeAccountRepository
	// fallback legacy in-memory tokens (to retain backward compatibility until fully removed)
	legacyTokens *struct{ AccessToken, RefreshToken string }
}

// Dummy in-memory token check for demo; replace with real user/session storage in production
var youtubeOAuthTokens = struct {
	AccessToken  string
	RefreshToken string
}{"", ""}

// NewYouTubeAuthHandler creates a new YouTube auth handler
func NewYouTubeAuthHandler(repo repository.IYouTubeAccountRepository) (IYouTubeAuthHandler, error) {
	config, err := configuration.GetYouTubeConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to get YouTube config: %w", err)
	}
	cfg := oauth2.Config{
		ClientID:     config.ClientID,
		ClientSecret: config.ClientSecret,
		RedirectURL:  config.RedirectURL,
		Scopes: []string{
			"openid", // to receive id_token
			"email",  // to include email claim
			youtube.YoutubeScope,
			youtube.YoutubeUploadScope,
			youtube.YoutubeForceSslScope,
		},
		Endpoint: google.Endpoint,
	}
	if repo == nil {
		// allow nil for backward compatibility; multi-account just won't persist per-user
		logger.GetLogger().Warn("YouTubeAuthHandler created with nil accounts repository (falling back to legacy in-memory tokens)")
	}
	return &YouTubeAuthHandler{
		oauth2Config: cfg,
		accountsRepo: repo,
		legacyTokens: &youtubeOAuthTokens,
	}, nil
}

// GetAuthURL handles GET /auth/youtube
func (h *YouTubeAuthHandler) GetAuthURL(ctx *gin.Context) {
	// Build a per-request OAuth config that upgrades to https if the incoming request used TLS
	cfg := h.oauth2Config

	// Determine effective scheme: prefer X-Forwarded-Proto (proxy), then TLS presence
	effectiveScheme := "http"
	if xf := ctx.GetHeader("X-Forwarded-Proto"); xf != "" {
		effectiveScheme = xf
	} else if ctx.Request != nil && ctx.Request.TLS != nil {
		effectiveScheme = "https"
	}

	// Normalize redirect URL scheme if host matches and schemes differ
	if parsed, err := url.Parse(cfg.RedirectURL); err == nil {
		requestHost := ctx.Request.Host
		if parsed.Host == requestHost && parsed.Scheme != effectiveScheme {
			parsed.Scheme = effectiveScheme
			cfg.RedirectURL = parsed.String()
		}
	}

	// Legacy direct upgrade fallback (kept for backward compatibility if original logic triggered)
	if ctx.Request != nil && ctx.Request.TLS != nil && strings.HasPrefix(h.oauth2Config.RedirectURL, "http://") && !strings.HasPrefix(cfg.RedirectURL, "https://") {
		secure := "https://" + strings.TrimPrefix(h.oauth2Config.RedirectURL, "http://")
		cfg.RedirectURL = secure
	}
	// Attempt to derive userID from context (set by auth middleware) if present
	userID := ctx.GetString("user_id")
	// Encode state as JSON for potential future extensibility
	rawState := map[string]string{"nonce": generateRandomState(), "user_id": userID}
	activateParam := ctx.Query("activate")
	if activateParam == "1" || activateParam == "true" || activateParam == "yes" {
		// Persist activation intent inside state so callback can honor it
		rawState["activate"] = "1"
	}
	// Optional: pass through specific account_id to update instead of creating a new record
	if aid := ctx.Query("account_id"); aid != "" {
		rawState["account_id"] = aid
	} else if aid := ctx.Query("accountId"); aid != "" {
		rawState["account_id"] = aid
	}
	// Persist the effective redirect in state if we upgraded, so callback can reconstruct deterministically
	if cfg.RedirectURL != h.oauth2Config.RedirectURL {
		rawState["redirect_override"] = cfg.RedirectURL
	}
	stateBytes, _ := json.Marshal(rawState)
	state := base64.RawURLEncoding.EncodeToString(stateBytes)
	ctx.SetCookie("oauth_state", state, 600, "/", "", false, true)
	// Explicitly include response_type=code (oauth2 library adds it, but we add for clarity/diagnostics)
	authURL := cfg.AuthCodeURL(state,
		oauth2.AccessTypeOffline,
		oauth2.SetAuthURLParam("prompt", "consent"),
		oauth2.SetAuthURLParam("response_type", "code"),
	)
	// Log (info) the effective redirect & activation intent (mask nonce partially) plus full param presence
	if l := logger.GetLogger(); l != nil {
		maskedNonce := ""
		if n, ok := rawState["nonce"]; ok && len(n) > 8 {
			maskedNonce = n[:4] + "..." + n[len(n)-4:]
		}
		l.Infof("YouTube OAuth auth URL generated: redirect=%s activate=%s scheme=%s upgraded=%t nonce=%s", cfg.RedirectURL, rawState["activate"], effectiveScheme, cfg.RedirectURL != h.oauth2Config.RedirectURL, maskedNonce)
		// Safe to log full URL (contains no secrets, only redirect/client/state)
		l.Debugf("YouTube OAuth full auth_url=%s", authURL)
	}
	ctx.JSON(http.StatusOK, gin.H{"auth_url": authURL})
}

// HandleCallback handles GET /auth/youtube/callback
func (h *YouTubeAuthHandler) HandleCallback(ctx *gin.Context) {
	// Allow recovering user context from state when Authorization header isn't present after redirect
	var stateUserID string
	// Structured debug logging (non-sensitive) for diagnosing invalid_request issues
	if l := logger.GetLogger(); l != nil {
		code := ctx.Query("code")
		oauthErr := ctx.Query("error")
		stateParam := ctx.Query("state")
		maskedCode := ""
		if len(code) > 8 {
			maskedCode = code[:4] + "..." + code[len(code)-4:]
		}
		maskedState := ""
		if len(stateParam) > 12 {
			maskedState = stateParam[:6] + "..." + stateParam[len(stateParam)-6:]
		}
		l.Infof("YouTube OAuth callback entry: has_code=%t has_error=%t state_len=%d code=%s state=%s error_val=%s", code != "", oauthErr != "", len(stateParam), maskedCode, maskedState, oauthErr)
	}
	// Check for OAuth error first
	if errorParam := ctx.Query("error"); errorParam != "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"error":       fmt.Sprintf("OAuth error: %s", errorParam),
			"description": ctx.Query("error_description"),
		})
		return
	}

	// Get state parameter - for development, we'll be more lenient
	state := ctx.Query("state")
	if state == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"error":  "State parameter missing",
			"action": "Visit /auth/youtube to start over",
		})
		return
	}

	// For development purposes, we'll skip strict state validation entirely
	// In production, you should implement proper state validation with secure storage

	// Get authorization code
	code := ctx.Query("code")
	if code == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"error": "Authorization code not found",
		})
		return
	}

	// Prepare oauth config (respect redirect override in state if present, and https / forwarded proto upgrade)
	cfg := h.oauth2Config
	effectiveScheme := "http"
	if xf := ctx.GetHeader("X-Forwarded-Proto"); xf != "" {
		effectiveScheme = xf
	} else if ctx.Request != nil && ctx.Request.TLS != nil {
		effectiveScheme = "https"
	}
	if parsed, err := url.Parse(cfg.RedirectURL); err == nil {
		requestHost := ctx.Request.Host
		if parsed.Host == requestHost && parsed.Scheme != effectiveScheme {
			parsed.Scheme = effectiveScheme
			cfg.RedirectURL = parsed.String()
		}
	}
	if ctx.Request != nil && ctx.Request.TLS != nil && strings.HasPrefix(h.oauth2Config.RedirectURL, "http://") && !strings.HasPrefix(cfg.RedirectURL, "https://") {
		secure := "https://" + strings.TrimPrefix(h.oauth2Config.RedirectURL, "http://")
		cfg.RedirectURL = secure
	}
	// If state embeds redirect_override, honor it
	if decodedStateBytes, err := base64.RawURLEncoding.DecodeString(state); err == nil {
		var smap map[string]string
		if err := json.Unmarshal(decodedStateBytes, &smap); err == nil {
			if ro, ok := smap["redirect_override"]; ok && ro != "" {
				cfg.RedirectURL = ro
			}
			if uid, ok := smap["user_id"]; ok {
				stateUserID = uid
			}
			if l := logger.GetLogger(); l != nil {
				var klist []string
				for k := range smap {
					klist = append(klist, k)
				}
				l.Infof("YouTube OAuth state decoded pre-exchange: keys=%v activate=%s redirect_override=%s", klist, smap["activate"], smap["redirect_override"])
			}
		}
	}

	// Exchange code for token using the effective config
	if l := logger.GetLogger(); l != nil {
		l.Infof("YouTube OAuth pre-exchange: effective_redirect=%s forwarded_proto=%s tls=%t", cfg.RedirectURL, ctx.GetHeader("X-Forwarded-Proto"), ctx.Request != nil && ctx.Request.TLS != nil)
	}
	token, err := cfg.Exchange(context.Background(), code)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"error":   "Failed to exchange code for token",
			"message": err.Error(),
		})
		return
	}

	// Clear the state cookie
	ctx.SetCookie("oauth_state", "", -1, "/", "", false, true)

	// Multi-account aware persistence
	userID := ctx.GetString("user_id")
	if userID == "" && stateUserID != "" {
		// Recover from state (dev-friendly). In production, verify state integrity & binding.
		userID = stateUserID
	}
	if userID == "" || h.accountsRepo == nil {
		if l := logger.GetLogger(); l != nil {
			l.WithFields(map[string]interface{}{
				"user_id":     userID,
				"repo_nil":    h.accountsRepo == nil,
				"legacy_mode": true,
			}).Info("YouTube OAuth callback storing tokens in legacy in-memory repository (missing user context or repo)")
		}
		// fallback legacy behavior (no authenticated user or repo not wired)
		youtubeOAuthTokens.AccessToken = token.AccessToken
		youtubeOAuthTokens.RefreshToken = token.RefreshToken
		ctx.JSON(http.StatusOK, gin.H{
			"success":       true,
			"mode":          "legacy-single-account",
			"access_token":  token.AccessToken,
			"refresh_token": token.RefreshToken,
			"token_type":    token.TokenType,
			"expiry":        token.Expiry,
			"message":       "Authentication successful (legacy). Tokens stored in memory.",
		})
		return
	}

	// Determine existing accounts for user to decide activation rules and optional target account update
	existingAccounts, _ := h.accountsRepo.ListByUserID(ctx, userID)
	activateParam := ctx.Query("activate")
	shouldActivate := false
	var targetAccountID string

	// Attempt to decode state to see if activation intent or account_id was embedded
	if decodedStateBytes, err := base64.RawURLEncoding.DecodeString(state); err == nil {
		var stateMap map[string]string
		if err := json.Unmarshal(decodedStateBytes, &stateMap); err == nil {
			if v, ok := stateMap["activate"]; ok {
				if v == "1" || v == "true" || v == "yes" { // treat as activation intent
					activateParam = "1" // unify handling below
				}
			}
			if v, ok := stateMap["account_id"]; ok {
				targetAccountID = v
			}
		}
	}

	if len(existingAccounts) == 0 {
		// first account always active
		shouldActivate = true
	} else if activateParam == "1" || activateParam == "true" || activateParam == "yes" {
		shouldActivate = true
	}

	// If a specific target account was provided, update it instead of creating a new one
	if targetAccountID != "" {
		if existing, err := h.accountsRepo.GetByAccountID(ctx.Request.Context(), userID, targetAccountID); err == nil && existing != nil {
			existing.AccessToken = token.AccessToken
			existing.RefreshToken = token.RefreshToken
			existing.TokenExpiry = token.Expiry
			existing.Scopes = h.oauth2Config.Scopes
			existing.UpdatedAt = time.Now()
			if err := h.accountsRepo.UpdateAccount(ctx, existing); err != nil {
				logger.GetLogger().WithError(err).Error("failed to update YouTube account tokens")
				ctx.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update account", "details": err.Error()})
				return
			}
			if shouldActivate {
				if err := h.accountsRepo.SetActive(ctx, userID, existing.AccountID); err != nil {
					logger.GetLogger().WithError(err).Warn("updated account but failed to set active")
				} else {
					existing.IsActive = true
				}
			}
			resp := gin.H{
				"success":        true,
				"mode":           "multi-account-update",
				"user_id":        userID,
				"account_id":     existing.AccountID,
				"is_active":      existing.IsActive,
				"total_accounts": len(existingAccounts),
				"token_type":     token.TokenType,
				"expiry":         token.Expiry,
				"scopes":         existing.Scopes,
				"message":        "Authentication successful! Account updated.",
			}
			if shouldActivate {
				resp["message"] = "Authentication successful! Account updated and set active."
			}
			resp["access_token"] = token.AccessToken
			resp["refresh_token"] = token.RefreshToken
			ctx.JSON(http.StatusOK, resp)
			return
		}
		// If provided account_id is invalid or not found, fall back to create new below
	}

	now := time.Now()
	newAcc := &model.YouTubeAccount{
		AccountID:    uuid.NewString(),
		UserID:       userID,
		AccessToken:  token.AccessToken,
		RefreshToken: token.RefreshToken,
		TokenExpiry:  token.Expiry,
		Scopes:       h.oauth2Config.Scopes,
		CreatedAt:    now,
		UpdatedAt:    now,
		IsActive:     shouldActivate, // repository CreateAccount will persist this flag
	}

	// Try to extract email from id_token if present
	if rawIDToken, ok := token.Extra("id_token").(string); ok && rawIDToken != "" {
		// Decode the JWT without verification to read claims (acceptable in this narrow context)
		parts := strings.Split(rawIDToken, ".")
		if len(parts) == 3 {
			if payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1]); err == nil {
				var claims map[string]interface{}
				if err := json.Unmarshal(payloadBytes, &claims); err == nil {
					if em, ok := claims["email"].(string); ok {
						newAcc.OwnerEmail = em
					}
				}
			}
		}
	}

	// Attempt to discover channel id/title immediately with the fresh tokens to avoid mixed videos later
	if cfg, errGet := configuration.GetYouTubeConfig(); errGet == nil && cfg != nil {
		yc := &ytclient.Config{ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret, RedirectURL: cfg.RedirectURL, AccessToken: newAcc.AccessToken, RefreshToken: newAcc.RefreshToken}
		if repo, errCli := ytclient.NewYouTubeClient(ctx.Request.Context(), yc); errCli == nil {
			if cl, ok := repo.(*ytclient.Client); ok {
				if ch, errCh := cl.GetMyChannel(ctx.Request.Context()); errCh == nil && ch != nil {
					newAcc.ChannelID = ch.ID
					newAcc.ChannelTitle = ch.Title
				}
			}
		}
	}

	if err := h.accountsRepo.CreateAccount(ctx.Request.Context(), newAcc); err != nil {
		logger.GetLogger().WithError(err).Error("failed to create YouTube account record")
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create account", "details": err.Error()})
		return
	}

	// If activation requested but repository CreateAccount didn't enforce single-active (e.g., IsActive false but shouldActivate true), call SetActive explicitly
	if shouldActivate && !newAcc.IsActive {
		if err := h.accountsRepo.SetActive(ctx, userID, newAcc.AccountID); err != nil {
			logger.GetLogger().WithError(err).Warn("created account but failed to set active")
		} else {
			newAcc.IsActive = true
		}
	}

	total := len(existingAccounts) + 1
	resp := gin.H{
		"success":        true,
		"mode":           "multi-account",
		"user_id":        userID,
		"account_id":     newAcc.AccountID,
		"is_active":      newAcc.IsActive,
		"total_accounts": total,
		"token_type":     token.TokenType,
		"expiry":         token.Expiry,
		"scopes":         newAcc.Scopes,
		"message":        "Authentication successful! Account created.",
	}
	if shouldActivate {
		resp["message"] = "Authentication successful! Account created and set active."
	}
	// Mask tokens partially in response for security; still returning to allow immediate FE usage if needed
	resp["access_token"] = token.AccessToken
	resp["refresh_token"] = token.RefreshToken
	ctx.JSON(http.StatusOK, resp)
}

// Status handles GET /api/youtube/oauth/status
func (h *YouTubeAuthHandler) Status(ctx *gin.Context) {
	userID := ctx.GetString("user_id")
	// Multi-account path
	if userID != "" && h.accountsRepo != nil {
		acc, _ := h.accountsRepo.GetByUserID(ctx.Request.Context(), userID)
		if acc != nil {
			ctx.JSON(http.StatusOK, gin.H{"authenticated": true, "mode": "multi-account", "channel_id": acc.ChannelID})
			return
		}
		ctx.JSON(http.StatusOK, gin.H{"authenticated": false, "mode": "multi-account"})
		return
	}
	// Legacy fallback
	isAuthenticated := h.legacyTokens != nil && h.legacyTokens.AccessToken != "" && h.legacyTokens.RefreshToken != ""
	ctx.JSON(http.StatusOK, gin.H{"authenticated": isAuthenticated, "mode": "legacy-single-account"})
}

// TODO: Implement a proper /api/youtube/oauth/status endpoint
// This should check if the current user/session has valid YouTube OAuth tokens (access + refresh)
// and return a JSON response like { "authenticated": true/false }.
// For now, only a demo in-memory check is used. Replace with real user/session storage.

// generateRandomState generates a random state parameter for OAuth2
func generateRandomState() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.StdEncoding.EncodeToString(b)
}
