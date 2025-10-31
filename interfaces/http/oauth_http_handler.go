package http

import (
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"

	"my-project/domain/model"
	dom "my-project/domain/oauth"
	"my-project/infrastructure/configuration"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt"
)

type OAuthHTTPHandler struct{ svc dom.OAuthService }

func NewOAuthHTTPHandler(svc dom.OAuthService) *OAuthHTTPHandler { return &OAuthHTTPHandler{svc: svc} }

func (h *OAuthHTTPHandler) Register(r *gin.Engine) {
	flagVal := os.Getenv("OAUTH_UNIFIED_ENABLED")
	fmt.Println("[unified-oauth] Register() invoked, flag=", flagVal)
	if flagVal != "true" {
		return
	}
	grp := r.Group("/auth/oauth")
	grp.POST("/url", h.generateURL)
	grp.GET("/callback", h.callback)
	grp.GET("/providers", h.providers)
	// Lightweight status endpoint for diagnostics (not part of public contract)
	grp.GET("/_status", func(c *gin.Context) {
		provs, _ := h.svc.GetProviders(c)
		c.JSON(http.StatusOK, gin.H{
			"feature_flag":   os.Getenv("OAUTH_UNIFIED_ENABLED"),
			"provider_count": len(provs),
			"providers":      provs,
		})
	})
}

func (h *OAuthHTTPHandler) generateURL(c *gin.Context) {
	var body struct {
		Provider      string   `json:"provider"`
		Capabilities  []string `json:"capabilities"`
		RedirectAfter string   `json:"redirect_after"`
		Prompt        string   `json:"prompt"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "bad_request"})
		return
	}
	// Extract current user from Authorization (optional). This allows linking
	// the OAuth session to the existing app user so accounts are added, not replaced.
	var userIDPtr *int64
	{
		authorization := c.Request.Header.Get("Authorization")
		if authorization == "" {
			if qt := c.Query("auth_token"); qt != "" {
				authorization = "Bearer " + qt
			}
		}
		if strings.HasPrefix(authorization, "Bearer ") {
			secretKey := configuration.C.App.SecretKey
			tokenStr := strings.TrimPrefix(authorization, "Bearer ")
			var claims model.UserClaims
			if token, err := jwt.ParseWithClaims(tokenStr, &claims, func(token *jwt.Token) (interface{}, error) { return []byte(secretKey), nil }); err == nil && token != nil && token.Valid {
				if claims.Issuer != "" {
					if id, err := strconv.ParseInt(claims.Issuer, 10, 64); err == nil {
						userIDPtr = &id
					}
				}
			}
		}
	}
	caps := make([]dom.Capability, 0, len(body.Capabilities))
	for _, v := range body.Capabilities {
		caps = append(caps, dom.Capability(v))
	}
	res, err := h.svc.GenerateAuthURL(c, dom.GenerateAuthURLRequest{Provider: body.Provider, UserID: userIDPtr, Capabilities: caps, RedirectAfter: body.RedirectAfter, Prompt: body.Prompt})
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, res)
}

func (h *OAuthHTTPHandler) callback(c *gin.Context) {
	provider := c.Query("provider") // optional now (can be inferred from state)
	req := dom.CallbackRequest{Provider: provider, State: c.Query("state"), Code: c.Query("code"), Error: c.Query("error")}
	res, err := h.svc.HandleCallback(c, req)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	// If RedirectAfter present, perform an HTML redirect passing JWT via fragment (avoid logging).
	if res.RedirectAfter != "" && c.Query("raw") != "1" { // raw=1 allows JSON retrieval for XHR flows
		target := res.RedirectAfter
		// Append JWT and metadata in URL fragment (not sent to server logs on next hop)
		fragment := fmt.Sprintf("#jwt=%s&provider=%s&new=%t&linked=%t", res.JWT, res.Provider, res.NewUser, res.Linked)
		c.Header("Content-Type", "text/html; charset=utf-8")
		c.String(http.StatusOK, "<html><head><script>window.location.replace('%s%s');</script></head><body>Redirecting...</body></html>", target, fragment)
		return
	}
	c.JSON(http.StatusOK, res)
}

func (h *OAuthHTTPHandler) providers(c *gin.Context) {
	list, err := h.svc.GetProviders(c)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, list)
}
