package http

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"my-project/domain/model"
	"my-project/domain/repository"
	"my-project/infrastructure/logger"

	"github.com/gin-gonic/gin"
)

// IYouTubeAccountCRUDHandler defines CRUD endpoints for stored YouTube accounts.
type IYouTubeAccountCRUDHandler interface {
	// New multi-account endpoints
	ListSelf(ctx *gin.Context)            // GET /api/youtube/accounts (current user all accounts)
	CreateSelf(ctx *gin.Context)          // POST /api/youtube/accounts (create new for current user)
	GetSelfAccount(ctx *gin.Context)      // GET /api/youtube/accounts/:accountId
	UpdateSelfAccount(ctx *gin.Context)   // PUT /api/youtube/accounts/:accountId
	DeleteSelfAccount(ctx *gin.Context)   // DELETE /api/youtube/accounts/:accountId
	ActivateSelfAccount(ctx *gin.Context) // POST /api/youtube/accounts/:accountId/activate
	// Convenience endpoints
	GetActiveSelfAccount(ctx *gin.Context)     // GET /api/youtube/accounts/active
	ActivateSelfByIdentifier(ctx *gin.Context) // POST /api/youtube/accounts/activate (by account_id | channel_id | owner_email)
	// Admin endpoints
	AdminListAll(ctx *gin.Context)              // GET /api/admin/youtube/accounts?limit=&offset=
	AdminActivateByAccountID(ctx *gin.Context)  // POST /api/admin/youtube/accounts/:accountId/activate
	AdminActivateByIdentifier(ctx *gin.Context) // POST /api/admin/youtube/accounts/activate

	// Legacy single-account compatible endpoints (will operate on active account)
	List(ctx *gin.Context)   // GET /api/youtube/accounts (legacy path when router wired differently)
	Get(ctx *gin.Context)    // GET /api/youtube/accounts/:userId (active)
	Upsert(ctx *gin.Context) // PUT /api/youtube/accounts/:userId (upsert active)
	Delete(ctx *gin.Context) // DELETE /api/youtube/accounts/:userId (delete active)
}

type YouTubeAccountCRUDHandler struct {
	repo repository.IYouTubeAccountRepository
}

func NewYouTubeAccountCRUDHandler(repo repository.IYouTubeAccountRepository) IYouTubeAccountCRUDHandler {
	return &YouTubeAccountCRUDHandler{repo: repo}
}

// parseFlexibleTokenExpiry attempts to parse a variety of common datetime inputs and normalize to time.RFC3339.
// Accepted examples:
//   - 2025-01-30T12:34:56Z (RFC3339)
//   - 2025-01-30T12:34:56 (assumed UTC)
//   - 2025-01-30T12:34 (assumed :00 seconds, UTC)
//   - 2025-01-30 12:34 (space instead of T, assumed :00 seconds, UTC)
//   - 2025-01-30 12:34:56 (space, assumed UTC)
//   - 2025-01-30T12:34:56+07:00 (RFC3339 with offset)
func parseFlexibleTokenExpiry(raw string) (time.Time, error) {
	// Trim surrounding spaces just in case
	s := raw
	// Direct RFC3339 first
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	// Candidate layouts (no timezone, assume UTC)
	candidateNoZone := []string{
		"2006-01-02T15:04:05", // full time no zone
		"2006-01-02 15:04:05", // space separator
		"2006-01-02T15:04",    // no seconds
		"2006-01-02 15:04",    // space, no seconds
	}
	for _, layout := range candidateNoZone {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	// Try parsing RFC3339 without seconds (Go does not have built-in, we can append :00Z if pattern matches)
	// Simple heuristic: length 16 like 2025-01-30T12:34 => append :00Z
	if len(s) == len("2006-01-02T15:04") && s[10] == 'T' {
		if t, err := time.Parse(time.RFC3339, s+":00Z"); err == nil {
			return t, nil
		}
	}
	// If ends without timezone but with seconds, append Z
	if len(s) == len("2006-01-02T15:04:05") && s[10] == 'T' {
		if t, err := time.Parse(time.RFC3339, s+"Z"); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized datetime format: %s", raw)
}

// List: GET /api/youtube/accounts?limit=&offset=
// ===================== NEW MULTI-ACCOUNT HANDLERS =====================

// ListSelf: GET /api/youtube/accounts
func (h *YouTubeAccountCRUDHandler) ListSelf(ctx *gin.Context) {
	if h.repo == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"error": "repository unavailable"})
		return
	}
	// If caller is admin and not forcing view=self, return global list (backward-compatible for FE Admin hitting /self)
	if isAdminCaller(ctx) && strings.ToLower(ctx.DefaultQuery("view", "all")) != "self" {
		h.AdminListAll(ctx)
		return
	}
	userID := ctx.GetString("user_id")
	if userID == "" {
		ctx.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	list, err := h.repo.ListByUserID(ctx, userID)
	if err != nil {
		logger.GetLogger().WithError(err).WithField("user_id", userID).Error("youtube_accounts_list_self_failed")
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	out := make([]gin.H, 0, len(list))
	for _, a := range list {
		if a == nil {
			continue
		}
		clone := *a
		hasAT := clone.AccessToken != ""
		hasRT := clone.RefreshToken != ""
		// Mask tokens for safety but indicate presence via booleans
		if len(clone.AccessToken) > 6 {
			clone.AccessToken = clone.AccessToken[:3] + "***"
		} else if hasAT {
			clone.AccessToken = "***"
		}
		if len(clone.RefreshToken) > 8 {
			clone.RefreshToken = clone.RefreshToken[:4] + "***"
		} else if hasRT {
			clone.RefreshToken = "***"
		}
		var expUnix *int64
		if !clone.TokenExpiry.IsZero() {
			v := clone.TokenExpiry.Unix()
			expUnix = &v
		}
		out = append(out, gin.H{
			"account_id":        clone.AccountID,
			"user_id":           clone.UserID,
			"channel_id":        clone.ChannelID,
			"channel_title":     clone.ChannelTitle,
			"owner_email":       clone.OwnerEmail,
			"access_token":      clone.AccessToken,  // masked
			"refresh_token":     clone.RefreshToken, // masked
			"has_access_token":  hasAT,
			"has_refresh_token": hasRT,
			"token_expiry":      clone.TokenExpiry,
			"token_expiry_unix": expUnix,
			"scopes":            clone.Scopes,
			"scopes_count":      len(clone.Scopes),
			"is_active":         clone.IsActive,
			"created_at":        clone.CreatedAt,
			"updated_at":        clone.UpdatedAt,
		})
	}
	ctx.JSON(http.StatusOK, gin.H{"data": out, "total": len(out)})
	// Body accepts one of: {"account_id": "..."} | {"channel_id": "..."} | {"owner_email": "..."} and optional {"user_id":"..."}
	// If user_id provided with non-account_id lookup, it narrows the search to that user.
}

// isAdminCaller checks ADMIN_USERS env against ctx user_name; supports ALL or * to allow any.
func isAdminCaller(ctx *gin.Context) bool {
	allowed := strings.TrimSpace(os.Getenv("ADMIN_USERS"))
	if strings.EqualFold(allowed, "ALL") || allowed == "*" {
		return true
	}
	uAny, ok := ctx.Get("user_name")
	if !ok {
		return false
	}
	userName, _ := uAny.(string)
	if userName == "" {
		return false
	}
	parts := strings.Split(allowed, ",")
	for _, p := range parts {
		if strings.EqualFold(strings.TrimSpace(p), userName) {
			return true
		}
	}
	return false
}

// AdminListAll: GET /api/admin/youtube/accounts
// Lists all accounts across all users (admin-only). Supports limit/offset query params.
func (h *YouTubeAccountCRUDHandler) AdminListAll(ctx *gin.Context) {
	if h.repo == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"error": "repository unavailable"})
		return
	}
	// parse pagination and filters
	limit := 100
	offset := 0
	if v := ctx.Query("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 1000 {
			limit = n
		}
	}
	if v := ctx.Query("offset"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			offset = n
		}
	}
	filter := repository.YouTubeAccountListFilter{
		UserID:       strings.TrimSpace(ctx.Query("user_id")),
		OwnerEmail:   strings.TrimSpace(ctx.Query("owner_email")),
		ChannelID:    strings.TrimSpace(ctx.Query("channel_id")),
		ChannelTitle: strings.TrimSpace(ctx.Query("channel_title")),
		Q:            strings.TrimSpace(ctx.Query("q")),
		Sort:         strings.TrimSpace(ctx.DefaultQuery("sort", "created_at:desc")),
		Limit:        limit,
		Offset:       offset,
	}
	useFiltered := filter.UserID != "" || filter.OwnerEmail != "" || filter.ChannelID != "" || filter.ChannelTitle != "" || filter.Q != "" || (filter.Sort != "" && filter.Sort != "created_at:desc")
	var list []*model.YouTubeAccount
	var total int
	var err error
	if useFiltered {
		list, total, err = h.repo.ListAccountsFiltered(ctx, filter)
	} else {
		list, total, err = h.repo.ListAccounts(ctx, limit, offset)
	}
	if err != nil {
		logger.GetLogger().WithError(err).Error("youtube_accounts_admin_list_failed")
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	out := make([]gin.H, 0, len(list))
	for _, a := range list {
		if a == nil {
			continue
		}
		clone := *a
		hasAT := clone.AccessToken != ""
		hasRT := clone.RefreshToken != ""
		if len(clone.AccessToken) > 6 {
			clone.AccessToken = clone.AccessToken[:3] + "***"
		} else if hasAT {
			clone.AccessToken = "***"
		}
		if len(clone.RefreshToken) > 8 {
			clone.RefreshToken = clone.RefreshToken[:4] + "***"
		} else if hasRT {
			clone.RefreshToken = "***"
		}
		out = append(out, gin.H{
			"account_id":        clone.AccountID,
			"user_id":           clone.UserID,
			"channel_id":        clone.ChannelID,
			"channel_title":     clone.ChannelTitle,
			"owner_email":       clone.OwnerEmail,
			"has_access_token":  hasAT,
			"has_refresh_token": hasRT,
			"is_active":         clone.IsActive,
			"scopes_count":      len(clone.Scopes),
			"created_at":        clone.CreatedAt,
			"updated_at":        clone.UpdatedAt,
		})
	}
	ctx.JSON(http.StatusOK, gin.H{"data": out, "total": total, "count": len(out), "limit": limit, "offset": offset})
}

// AdminActivateByAccountID: POST /api/admin/youtube/accounts/:accountId/activate
// Activates the specified account_id for its owning user (admin-only)
func (h *YouTubeAccountCRUDHandler) AdminActivateByAccountID(ctx *gin.Context) {
	if h.repo == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"error": "repository unavailable"})
		return
	}
	if !isAdminCaller(ctx) {
		ctx.JSON(http.StatusForbidden, gin.H{"error": "forbidden"})
		return
	}
	accID := strings.TrimSpace(ctx.Param("accountId"))
	if accID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "accountId is required"})
		return
	}
	acc, err := h.repo.GetAccountByAccountIDGlobal(ctx, accID)
	if err != nil {
		logger.GetLogger().WithError(err).WithField("account_id", accID).Error("admin_get_account_global_failed")
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": "failed to fetch account"})
		return
	}
	if acc == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"error": "account not found"})
		return
	}
	if err := h.repo.SetActive(ctx, acc.UserID, acc.AccountID); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			ctx.JSON(http.StatusNotFound, gin.H{"error": "account not found"})
			return
		}
		logger.GetLogger().WithError(err).WithFields(map[string]interface{}{"user_id": acc.UserID, "account_id": acc.AccountID}).Error("admin_activate_account_failed")
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": "failed to activate account"})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"message": "activated", "account_id": acc.AccountID, "user_id": acc.UserID})
}

// AdminActivateByIdentifier: POST /api/admin/youtube/accounts/activate
// Body accepts one of: {"account_id": "..."} | {"channel_id": "..."} | {"owner_email": "..."} and optional {"user_id":"..."}
// If user_id provided with non-account_id lookup, it narrows the search to that user.
func (h *YouTubeAccountCRUDHandler) AdminActivateByIdentifier(ctx *gin.Context) {
	if h.repo == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"error": "repository unavailable"})
		return
	}
	if !isAdminCaller(ctx) {
		ctx.JSON(http.StatusForbidden, gin.H{"error": "forbidden"})
		return
	}
	var payload struct {
		AccountID  string `json:"account_id"`
		ChannelID  string `json:"channel_id"`
		OwnerEmail string `json:"owner_email"`
		UserID     string `json:"user_id"`
	}
	if err := ctx.ShouldBindJSON(&payload); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	var target *model.YouTubeAccount
	var err error
	if strings.TrimSpace(payload.AccountID) != "" {
		target, err = h.repo.GetAccountByAccountIDGlobal(ctx, strings.TrimSpace(payload.AccountID))
		if err != nil {
			logger.GetLogger().WithError(err).Error("admin_global_get_by_account_id_failed")
			ctx.JSON(http.StatusInternalServerError, gin.H{"error": "failed to fetch account"})
			return
		}
	} else if strings.TrimSpace(payload.ChannelID) != "" || strings.TrimSpace(payload.OwnerEmail) != "" {
		filter := repository.YouTubeAccountListFilter{
			UserID:     strings.TrimSpace(payload.UserID),
			ChannelID:  strings.TrimSpace(payload.ChannelID),
			OwnerEmail: strings.TrimSpace(payload.OwnerEmail),
			Limit:      1,
			Offset:     0,
		}
		list, _, ferr := h.repo.ListAccountsFiltered(ctx, filter)
		if ferr != nil {
			logger.GetLogger().WithError(ferr).Error("admin_global_list_filtered_failed")
			ctx.JSON(http.StatusInternalServerError, gin.H{"error": "failed to search account"})
			return
		}
		if len(list) > 0 {
			target = list[0]
		}
	} else {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "one of account_id, channel_id, owner_email is required"})
		return
	}
	if target == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"error": "account not found"})
		return
	}
	if err := h.repo.SetActive(ctx, target.UserID, target.AccountID); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			ctx.JSON(http.StatusNotFound, gin.H{"error": "account not found"})
			return
		}
		logger.GetLogger().WithError(err).WithFields(map[string]interface{}{"user_id": target.UserID, "account_id": target.AccountID}).Error("admin_activate_by_identifier_failed")
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": "failed to activate account"})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"message": "activated", "account_id": target.AccountID, "user_id": target.UserID})
}

// CreateSelf: POST /api/youtube/accounts (body same fields; optionally is_active bool to request activation)
func (h *YouTubeAccountCRUDHandler) CreateSelf(ctx *gin.Context) {
	if h.repo == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"error": "repository unavailable"})
		return
	}
	userID := ctx.GetString("user_id")
	if userID == "" {
		ctx.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	var payload struct {
		ChannelID    string   `json:"channel_id"`
		ChannelTitle string   `json:"channel_title"`
		AccessToken  string   `json:"access_token"`
		RefreshToken string   `json:"refresh_token"`
		TokenExpiry  string   `json:"token_expiry"`
		Scopes       []string `json:"scopes"`
		IsActive     *bool    `json:"is_active"`
	}
	if err := ctx.ShouldBindJSON(&payload); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	var expiry time.Time
	if payload.TokenExpiry != "" {
		t, err := parseFlexibleTokenExpiry(payload.TokenExpiry)
		if err != nil {
			ctx.JSON(http.StatusBadRequest, gin.H{"error": "invalid token_expiry", "detail": err.Error()})
			return
		}
		expiry = t
	}
	now := time.Now()
	acc := &model.YouTubeAccount{
		AccountID:    fmt.Sprintf("acct-%d", now.UnixNano()), // simple unique id; OAuth path uses uuid
		UserID:       userID,
		ChannelID:    payload.ChannelID,
		ChannelTitle: payload.ChannelTitle,
		AccessToken:  payload.AccessToken,
		RefreshToken: payload.RefreshToken,
		TokenExpiry:  expiry,
		Scopes:       payload.Scopes,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if payload.IsActive != nil {
		acc.IsActive = *payload.IsActive
	}
	// If requesting active, repository SetActive will be used after create
	if err := h.repo.CreateAccount(ctx, acc); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if acc.IsActive { // ensure single active
		_ = h.repo.SetActive(ctx, userID, acc.AccountID)
	}
	ctx.JSON(http.StatusCreated, gin.H{"message": "created", "account_id": acc.AccountID})
}

// GetSelfAccount: GET /api/youtube/accounts/:accountId
func (h *YouTubeAccountCRUDHandler) GetSelfAccount(ctx *gin.Context) {
	if h.repo == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"error": "repository unavailable"})
		return
	}
	userID := ctx.GetString("user_id")
	if userID == "" {
		ctx.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	accID := ctx.Param("accountId")
	acc, err := h.repo.GetByAccountID(ctx, userID, accID)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if acc == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	clone := *acc
	if len(clone.AccessToken) > 6 {
		clone.AccessToken = clone.AccessToken[:3] + "***"
	}
	if len(clone.RefreshToken) > 8 {
		clone.RefreshToken = clone.RefreshToken[:4] + "***"
	}
	ctx.JSON(http.StatusOK, gin.H{"data": clone})
}

// UpdateSelfAccount: PUT /api/youtube/accounts/:accountId
func (h *YouTubeAccountCRUDHandler) UpdateSelfAccount(ctx *gin.Context) {
	if h.repo == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"error": "repository unavailable"})
		return
	}
	userID := ctx.GetString("user_id")
	if userID == "" {
		ctx.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	accID := ctx.Param("accountId")
	existing, err := h.repo.GetByAccountID(ctx, userID, accID)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if existing == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	var payload struct {
		ChannelID    *string  `json:"channel_id"`
		ChannelTitle *string  `json:"channel_title"`
		OwnerEmail   *string  `json:"owner_email"`
		AccessToken  *string  `json:"access_token"`
		RefreshToken *string  `json:"refresh_token"`
		TokenExpiry  *string  `json:"token_expiry"`
		Scopes       []string `json:"scopes"`
		IsActive     *bool    `json:"is_active"`
	}
	if err := ctx.ShouldBindJSON(&payload); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if payload.ChannelID != nil {
		existing.ChannelID = *payload.ChannelID
	}
	if payload.ChannelTitle != nil {
		existing.ChannelTitle = *payload.ChannelTitle
	}
	if payload.OwnerEmail != nil {
		existing.OwnerEmail = *payload.OwnerEmail
	}
	if payload.AccessToken != nil {
		existing.AccessToken = *payload.AccessToken
	}
	if payload.RefreshToken != nil {
		existing.RefreshToken = *payload.RefreshToken
	}
	if payload.TokenExpiry != nil && *payload.TokenExpiry != "" {
		t, perr := parseFlexibleTokenExpiry(*payload.TokenExpiry)
		if perr != nil {
			ctx.JSON(http.StatusBadRequest, gin.H{"error": "invalid token_expiry", "detail": perr.Error()})
			return
		}
		existing.TokenExpiry = t
	}
	if len(payload.Scopes) > 0 {
		existing.Scopes = payload.Scopes
	}
	existing.UpdatedAt = time.Now()
	if err := h.repo.UpdateAccount(ctx, existing); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if payload.IsActive != nil && *payload.IsActive {
		_ = h.repo.SetActive(ctx, userID, existing.AccountID)
	}
	ctx.JSON(http.StatusOK, gin.H{"message": "updated"})
}

// DeleteSelfAccount: DELETE /api/youtube/accounts/:accountId
func (h *YouTubeAccountCRUDHandler) DeleteSelfAccount(ctx *gin.Context) {
	if h.repo == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"error": "repository unavailable"})
		return
	}
	userID := ctx.GetString("user_id")
	if userID == "" {
		ctx.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	accID := ctx.Param("accountId")
	if err := h.repo.DeleteAccountByID(ctx, userID, accID); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"message": "deleted"})
}

// ActivateSelfAccount: POST /api/youtube/accounts/:accountId/activate
func (h *YouTubeAccountCRUDHandler) ActivateSelfAccount(ctx *gin.Context) {
	if h.repo == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"error": "repository unavailable"})
		return
	}
	userID := ctx.GetString("user_id")
	if userID == "" {
		ctx.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	accID := ctx.Param("accountId")
	if strings.TrimSpace(accID) == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "accountId is required"})
		return
	}
	// Verify the account belongs to the current user before attempting activation
	acc, err := h.repo.GetByAccountID(ctx, userID, accID)
	if err != nil {
		logger.GetLogger().WithError(err).WithFields(map[string]interface{}{"user_id": userID, "account_id": accID}).Error("youtube_account_get_by_id_failed")
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": "failed to fetch account"})
		return
	}
	if acc == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"error": "account not found"})
		return
	}
	if err := h.repo.SetActive(ctx, userID, accID); err != nil {
		// Map repository-level not found to HTTP 404
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			ctx.JSON(http.StatusNotFound, gin.H{"error": "account not found"})
			return
		}
		logger.GetLogger().WithError(err).WithFields(map[string]interface{}{"user_id": userID, "account_id": accID}).Error("youtube_account_activate_failed")
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": "failed to activate account"})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"message": "activated"})
}

// GetActiveSelfAccount: GET /api/youtube/accounts/active
func (h *YouTubeAccountCRUDHandler) GetActiveSelfAccount(ctx *gin.Context) {
	if h.repo == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"error": "repository unavailable"})
		return
	}
	userID := ctx.GetString("user_id")
	if userID == "" {
		ctx.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	acc, err := h.repo.GetActiveByUserID(ctx, userID)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if acc == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	clone := *acc
	if len(clone.AccessToken) > 6 {
		clone.AccessToken = clone.AccessToken[:3] + "***"
	} else if clone.AccessToken != "" {
		clone.AccessToken = "***"
	}
	if len(clone.RefreshToken) > 8 {
		clone.RefreshToken = clone.RefreshToken[:4] + "***"
	} else if clone.RefreshToken != "" {
		clone.RefreshToken = "***"
	}
	ctx.JSON(http.StatusOK, gin.H{"data": clone})
}

// ActivateSelfByIdentifier: POST /api/youtube/accounts/activate
// Body accepts one of: {"account_id": "..."} | {"channel_id": "..."} | {"owner_email": "..."}
// If multiple are provided, precedence is account_id > channel_id > owner_email.
func (h *YouTubeAccountCRUDHandler) ActivateSelfByIdentifier(ctx *gin.Context) {
	if h.repo == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"error": "repository unavailable"})
		return
	}
	userID := ctx.GetString("user_id")
	if userID == "" {
		ctx.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	var payload struct {
		AccountID  string `json:"account_id"`
		ChannelID  string `json:"channel_id"`
		OwnerEmail string `json:"owner_email"`
	}
	if err := ctx.ShouldBindJSON(&payload); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	var target *model.YouTubeAccount
	var err error
	// account_id takes precedence
	if strings.TrimSpace(payload.AccountID) != "" {
		target, err = h.repo.GetByAccountID(ctx, userID, strings.TrimSpace(payload.AccountID))
		if err != nil {
			logger.GetLogger().WithError(err).WithFields(map[string]interface{}{"user_id": userID}).Error("youtube_account_get_by_account_id_failed")
			ctx.JSON(http.StatusInternalServerError, gin.H{"error": "failed to fetch account"})
			return
		}
	} else if strings.TrimSpace(payload.ChannelID) != "" { // then channel_id
		// No direct repo method; list user's accounts and match channel id
		list, lerr := h.repo.ListByUserID(ctx, userID)
		if lerr != nil {
			logger.GetLogger().WithError(lerr).WithField("user_id", userID).Error("youtube_accounts_list_by_user_failed")
			ctx.JSON(http.StatusInternalServerError, gin.H{"error": "failed to list accounts"})
			return
		}
		cid := strings.TrimSpace(payload.ChannelID)
		for _, a := range list {
			if a != nil && (a.ChannelID == cid || strings.EqualFold(a.ChannelID, cid)) {
				target = a
				break
			}
		}
	} else if strings.TrimSpace(payload.OwnerEmail) != "" { // finally owner_email
		target, err = h.repo.FindByOwnerEmail(ctx, userID, strings.TrimSpace(payload.OwnerEmail))
		if err != nil {
			logger.GetLogger().WithError(err).WithFields(map[string]interface{}{"user_id": userID}).Error("youtube_account_find_by_email_failed")
			ctx.JSON(http.StatusInternalServerError, gin.H{"error": "failed to fetch account"})
			return
		}
	} else {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "one of account_id, channel_id, owner_email is required"})
		return
	}

	if target == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"error": "account not found"})
		return
	}
	if err := h.repo.SetActive(ctx, userID, target.AccountID); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			ctx.JSON(http.StatusNotFound, gin.H{"error": "account not found"})
			return
		}
		logger.GetLogger().WithError(err).WithFields(map[string]interface{}{"user_id": userID, "account_id": target.AccountID}).Error("youtube_account_activate_by_identifier_failed")
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": "failed to activate account"})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"message": "activated", "account_id": target.AccountID})
}

// ===================== LEGACY SINGLE-ACCOUNT HANDLERS (retain) =====================

func (h *YouTubeAccountCRUDHandler) List(ctx *gin.Context) {
	// Show ALL accounts by default (align with multi-account ListSelf)
	if h.repo == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"error": "repository unavailable"})
		return
	}
	userID := ctx.GetString("user_id")
	if userID == "" {
		ctx.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	list, err := h.repo.ListByUserID(ctx, userID)
	if err != nil {
		logger.GetLogger().WithError(err).WithField("user_id", userID).Error("youtube_accounts_list_legacy_failed")
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	out := make([]gin.H, 0, len(list))
	for _, a := range list {
		if a == nil {
			continue
		}
		clone := *a
		hasAT := clone.AccessToken != ""
		hasRT := clone.RefreshToken != ""
		if len(clone.AccessToken) > 6 {
			clone.AccessToken = clone.AccessToken[:3] + "***"
		} else if hasAT {
			clone.AccessToken = "***"
		}
		if len(clone.RefreshToken) > 8 {
			clone.RefreshToken = clone.RefreshToken[:4] + "***"
		} else if hasRT {
			clone.RefreshToken = "***"
		}
		var expUnix *int64
		if !clone.TokenExpiry.IsZero() {
			v := clone.TokenExpiry.Unix()
			expUnix = &v
		}
		out = append(out, gin.H{
			"account_id":        clone.AccountID,
			"user_id":           clone.UserID,
			"channel_id":        clone.ChannelID,
			"channel_title":     clone.ChannelTitle,
			"owner_email":       clone.OwnerEmail,
			"access_token":      clone.AccessToken,  // masked
			"refresh_token":     clone.RefreshToken, // masked
			"has_access_token":  hasAT,
			"has_refresh_token": hasRT,
			"token_expiry":      clone.TokenExpiry,
			"token_expiry_unix": expUnix,
			"scopes":            clone.Scopes,
			"scopes_count":      len(clone.Scopes),
			"is_active":         clone.IsActive,
			"created_at":        clone.CreatedAt,
			"updated_at":        clone.UpdatedAt,
		})
	}
	ctx.JSON(http.StatusOK, gin.H{"data": out, "total": len(out)})
}

// Get: GET /api/youtube/accounts/:userId
func (h *YouTubeAccountCRUDHandler) Get(ctx *gin.Context) {
	if h.repo == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"error": "repository unavailable"})
		return
	}
	requestedID := ctx.Param("userId")
	userIDAny, exists := ctx.Get("user_id")
	if !exists || userIDAny == "" {
		ctx.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	currentID, _ := userIDAny.(string)
	if requestedID == "" { // backward compatibility: wrapper route /api/youtube/account has no :userId segment
		requestedID = currentID
	}
	if requestedID != currentID {
		ctx.JSON(http.StatusForbidden, gin.H{"error": "forbidden"})
		return
	}
	acc, err := h.repo.GetActiveByUserID(ctx, currentID)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if acc == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	clone := *acc
	if len(clone.AccessToken) > 6 {
		clone.AccessToken = clone.AccessToken[:3] + "***"
	}
	if len(clone.RefreshToken) > 8 {
		clone.RefreshToken = clone.RefreshToken[:4] + "***"
	}
	ctx.JSON(http.StatusOK, gin.H{"data": clone})
}

// Upsert: PUT /api/youtube/accounts/:userId
// Body: {"channel_id":"","channel_title":"","access_token":"","refresh_token":"","token_expiry":"RFC3339","scopes":["..."]}
func (h *YouTubeAccountCRUDHandler) Upsert(ctx *gin.Context) {
	if h.repo == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"error": "repository unavailable"})
		return
	}
	requestedID := ctx.Param("userId")
	userIDAny, exists := ctx.Get("user_id")
	if !exists || userIDAny == "" {
		ctx.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	currentID, _ := userIDAny.(string)
	if requestedID == "" { // wrapper route /api/youtube/account
		requestedID = currentID
	}
	if requestedID != currentID {
		ctx.JSON(http.StatusForbidden, gin.H{"error": "forbidden"})
		return
	}
	var payload struct {
		ChannelID    string   `json:"channel_id"`
		ChannelTitle string   `json:"channel_title"`
		AccessToken  string   `json:"access_token"`
		RefreshToken string   `json:"refresh_token"`
		TokenExpiry  string   `json:"token_expiry"`
		Scopes       []string `json:"scopes"`
	}
	if err := ctx.ShouldBindJSON(&payload); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	var expiry time.Time
	if payload.TokenExpiry != "" {
		t, err := parseFlexibleTokenExpiry(payload.TokenExpiry)
		if err != nil {
			ctx.JSON(http.StatusBadRequest, gin.H{"error": "invalid token_expiry", "detail": err.Error()})
			return
		}
		expiry = t
	}
	acc := &model.YouTubeAccount{
		UserID:       currentID,
		ChannelID:    payload.ChannelID,
		ChannelTitle: payload.ChannelTitle,
		AccessToken:  payload.AccessToken,
		RefreshToken: payload.RefreshToken,
		TokenExpiry:  expiry,
		Scopes:       payload.Scopes,
		UpdatedAt:    time.Now(),
	}
	// Preserve CreatedAt if exists
	existing, _ := h.repo.GetActiveByUserID(context.Background(), currentID)
	if existing != nil {
		acc.CreatedAt = existing.CreatedAt
	} else {
		acc.CreatedAt = time.Now()
	}
	if err := h.repo.SaveOrUpdateAccount(ctx, acc); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	logger.GetLogger().WithField("user_id", currentID).Info("YouTube account upserted via CRUD endpoint")
	ctx.JSON(http.StatusOK, gin.H{"message": "upserted"})
}

// Delete: DELETE /api/youtube/accounts/:userId
func (h *YouTubeAccountCRUDHandler) Delete(ctx *gin.Context) {
	if h.repo == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"error": "repository unavailable"})
		return
	}
	requestedID := ctx.Param("userId")
	userIDAny, exists := ctx.Get("user_id")
	if !exists || userIDAny == "" {
		ctx.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	currentID, _ := userIDAny.(string)
	if requestedID == "" { // wrapper route /api/youtube/account
		requestedID = currentID
	}
	if requestedID != currentID {
		ctx.JSON(http.StatusForbidden, gin.H{"error": "forbidden"})
		return
	}
	if err := h.repo.DeleteAccount(ctx, currentID); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"message": "deleted"})
}
