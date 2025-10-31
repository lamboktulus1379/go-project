package http

import (
	"net/http"
	"os"
	"strings"

	"my-project/infrastructure/configuration"

	"github.com/gin-gonic/gin"
)

// AuthStatusHandler aggregates status for all auth providers.
// This is intentionally lightweight and does not attempt to call remote APIs; it only inspects
// local configuration / instantiated handlers and (for facebook) whether token storage is wired.
// Response shape (subject to extension):
//
//	{
//	  "providers": [
//	     {"name":"google","enabled":true,"client_id_prefix":"1234567890-","details": { }},
//	     {"name":"youtube","enabled":true,"client_id_prefix":"abc123.apps.","details": {"configured_scopes": ["..."]}},
//	     {"name":"facebook","enabled":false,"client_id_prefix":"","details": {}}
//	  ]
//	}
//
// A minimal subset (enabled + id prefix) lets the frontend decide which login buttons to render.
type AuthStatusHandler struct {
	google   IGoogleOAuthHandler
	facebook IFacebookOAuthHandler
	// youtube does not implement a unified interface here; we read config directly.
}

func NewAuthStatusHandler(google IGoogleOAuthHandler, facebook IFacebookOAuthHandler) *AuthStatusHandler {
	return &AuthStatusHandler{google: google, facebook: facebook}
}

type providerStatus struct {
	Name           string      `json:"name"`
	Enabled        bool        `json:"enabled"`
	ClientIDPrefix string      `json:"client_id_prefix"`
	Details        interface{} `json:"details"`
}

func firstPart(id string) string {
	if id == "" {
		return ""
	}
	// Show at most first 16 chars (or up to first '.') to avoid leaking full client IDs.
	max := 16
	if len(id) < max {
		max = len(id)
	}
	cut := id[:max]
	if dot := strings.Index(cut, "."); dot > 0 {
		return cut[:dot+1]
	}
	return cut
}

// GetStatus returns aggregated provider status
func (h *AuthStatusHandler) GetStatus(c *gin.Context) {
	providers := []providerStatus{}

	// Google: accept either GOOGLE_OAUTH_CLIENT_ID (preferred) or legacy GOOGLE_CLIENT_ID
	rawCID := os.Getenv("GOOGLE_OAUTH_CLIENT_ID")
	if rawCID == "" {
		rawCID = os.Getenv("GOOGLE_CLIENT_ID")
	}
	rawSecret := os.Getenv("GOOGLE_OAUTH_CLIENT_SECRET")
	if rawSecret == "" {
		rawSecret = os.Getenv("GOOGLE_CLIENT_SECRET")
	}
	redirect := os.Getenv("GOOGLE_OAUTH_REDIRECT_URI")
	enabled := rawCID != "" && rawSecret != "" && redirect != "" && h.google != nil
	googleDetails := gin.H{}
	if enabled {
		googleDetails["redirect_uri"] = redirect
		googleDetails["scopes"] = []string{"openid", "email", "profile"}
	}
	providers = append(providers, providerStatus{
		Name:           "google",
		Enabled:        enabled,
		ClientIDPrefix: firstPart(rawCID),
		Details:        googleDetails,
	})

	// YouTube (from configuration)
	yCfg := configuration.C.YouTube
	providers = append(providers, providerStatus{
		Name:           "youtube",
		Enabled:        yCfg.ClientID != "" && yCfg.ClientSecret != "",
		ClientIDPrefix: firstPart(yCfg.ClientID),
		Details: gin.H{
			"scopes_configured": yCfg.Scopes,
		},
	})

	// Facebook
	if h.facebook != nil {
		fb := configuration.C.OAuth.Facebook
		providers = append(providers, providerStatus{
			Name:           "facebook",
			Enabled:        fb.ClientID != "" && fb.ClientSecret != "",
			ClientIDPrefix: firstPart(fb.ClientID),
			Details:        gin.H{},
		})
	} else {
		fb := configuration.C.OAuth.Facebook
		if fb.ClientID != "" {
			providers = append(providers, providerStatus{Name: "facebook", Enabled: false, ClientIDPrefix: firstPart(fb.ClientID)})
		} else {
			providers = append(providers, providerStatus{Name: "facebook", Enabled: false})
		}
	}

	c.JSON(http.StatusOK, gin.H{"providers": providers})
}
