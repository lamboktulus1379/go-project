package http

import (
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"my-project/domain/model"
	"my-project/domain/repository"
	"my-project/infrastructure/configuration"
	"my-project/infrastructure/logger"
	"my-project/infrastructure/utils"

	"github.com/gin-gonic/gin"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// IGoogleOAuthHandler defines Google sign-in endpoints
type IGoogleOAuthHandler interface {
	GetAuthURL(ctx *gin.Context)
	Callback(ctx *gin.Context)
	Status(ctx *gin.Context)
}

type googleOAuthHandler struct {
	userRepo repository.IUser
	config   *oauth2.Config
}

// NewGoogleOAuthHandler constructs a handler if Google OAuth configured; returns nil otherwise.
func NewGoogleOAuthHandler(userRepo repository.IUser) IGoogleOAuthHandler {
	clientID := os.Getenv("GOOGLE_OAUTH_CLIENT_ID")
	clientSecret := os.Getenv("GOOGLE_OAUTH_CLIENT_SECRET")
	redirectURI := os.Getenv("GOOGLE_OAUTH_REDIRECT_URI")
	if clientID == "" || clientSecret == "" || redirectURI == "" {
		return nil
	}
	scopes := []string{"openid", "email", "profile"}
	return &googleOAuthHandler{userRepo: userRepo, config: &oauth2.Config{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		RedirectURL:  redirectURI,
		Scopes:       scopes,
		Endpoint:     google.Endpoint,
	}}
}

// randomState generates a CSRF state token.
func googleRandState() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// GetAuthURL returns the Google OAuth authorization URL.
func (h *googleOAuthHandler) GetAuthURL(c *gin.Context) {
	if h == nil || h.config == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "google oauth not configured"})
		return
	}
	state := googleRandState()
	// store state in memory (simple); for production consider redis or signed state
	// We piggy-back gin context just to echo state; verification occurs in callback via map (global package var)
	storeGoogleState(state, time.Now().Add(10*time.Minute))
	authURL := h.config.AuthCodeURL(state, oauth2.SetAuthURLParam("access_type", "offline"), oauth2.SetAuthURLParam("prompt", "consent"))
	c.JSON(http.StatusOK, gin.H{"auth_url": authURL, "state": state})
}

// Callback handles Google OAuth redirect, creates or fetches a user, issues JWT.
func (h *googleOAuthHandler) Callback(c *gin.Context) {
	lg := logger.GetLogger()
	if h == nil || h.config == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "google oauth not configured"})
		return
	}
	state := c.Query("state")
	code := c.Query("code")
	if code == "" || state == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "missing_code_or_state"})
		return
	}
	if !consumeGoogleState(state) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_state"})
		return
	}
	tok, err := h.config.Exchange(c.Request.Context(), code)
	if err != nil {
		lg.WithField("error", err).Error("google exchange failed")
		c.JSON(http.StatusBadGateway, gin.H{"error": "token_exchange_failed"})
		return
	}
	// Fetch userinfo (OIDC). We request profile+email so userinfo endpoint returns standard claims.
	userInfoReq, _ := http.NewRequest("GET", "https://www.googleapis.com/oauth2/v3/userinfo", nil)
	h.config.Client(c.Request.Context(), tok).Do(userInfoReq) // ensure token valid first (ignored response)
	resp, err := h.config.Client(c.Request.Context(), tok).Get("https://www.googleapis.com/oauth2/v3/userinfo")
	if err != nil {
		lg.WithField("error", err).Error("userinfo request failed")
		c.JSON(http.StatusBadGateway, gin.H{"error": "userinfo_failed"})
		return
	}
	defer resp.Body.Close()
	var ui struct {
		Sub           string `json:"sub"`
		Email         string `json:"email"`
		EmailVerified bool   `json:"email_verified"`
		Name          string `json:"name"`
		Picture       string `json:"picture"`
		GivenName     string `json:"given_name"`
		FamilyName    string `json:"family_name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&ui); err != nil {
		lg.WithField("error", err).Error("decode userinfo")
		c.JSON(http.StatusBadGateway, gin.H{"error": "parse_userinfo_failed"})
		return
	}
	if ui.Sub == "" {
		c.JSON(http.StatusBadGateway, gin.H{"error": "missing_sub"})
		return
	}
	// Normalize values
	email := strings.ToLower(ui.Email)
	display := ui.Name
	if display == "" {
		display = ui.GivenName + " " + ui.FamilyName
	}
	// Attempt to find existing user by username == email (simplest mapping)
	var user model.User
	user, err = h.userRepo.GetByUserName(c.Request.Context(), email)
	if err != nil || user.ID == 0 {
		// Create user with generated password placeholder
		// Hash a deterministic placeholder password (Google sub + email) using MD5 to match existing scheme
		raw := ui.Sub + email
		hashed := fmt.Sprintf("%x", md5.Sum([]byte(raw)))
		newUser := model.User{UserName: email, Name: display, Password: hashed}
		if createErr := h.userRepo.CreateUser(c.Request.Context(), newUser); createErr != nil {
			lg.WithField("error", createErr).Error("create user failed")
			c.JSON(http.StatusInternalServerError, gin.H{"error": "user_create_failed"})
			return
		}
		// refetch to get ID
		user, _ = h.userRepo.GetByUserName(c.Request.Context(), email)
	}
	// Build JWT consistent with existing login flow
	secretKey := configuration.C.App.SecretKey
	expiration := time.Now().Add(24 * time.Hour)
	claims := map[string]interface{}{"user_name": user.UserName, "exp": expiration.Unix(), "iss": fmt.Sprint(user.ID)}
	tokenStr, err := utils.GenerateToken(claims, secretKey)
	if err != nil {
		lg.WithField("error", err).Error("jwt generation failed")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "jwt_failed"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"token": tokenStr, "expires_at": expiration.Unix(), "user": gin.H{"id": user.ID, "user_name": user.UserName, "name": user.Name}})
}

// Status reports whether Google OAuth is enabled and basic config presence.
func (h *googleOAuthHandler) Status(c *gin.Context) {
	if h == nil || h.config == nil {
		c.JSON(http.StatusOK, gin.H{"enabled": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"enabled": true, "client_id_prefix": h.config.ClientID[0:8]})
}

// --- simple in-memory state storage (best-effort) ---
var googleStateStore = struct {
	m map[string]time.Time
}{m: map[string]time.Time{}}

func storeGoogleState(state string, exp time.Time) {
	googleStateStore.m[state] = exp
}

func consumeGoogleState(state string) bool {
	exp, ok := googleStateStore.m[state]
	if !ok || time.Now().After(exp) {
		return false
	}
	delete(googleStateStore.m, state)
	return true
}

// Cleanup expired states (best effort). Call periodically from main if desired.
func CleanupExpiredGoogleStates() {
	now := time.Now()
	for k, v := range googleStateStore.m {
		if now.After(v) {
			delete(googleStateStore.m, k)
		}
	}
}
