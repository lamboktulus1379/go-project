package middleware

import (
	"net/http"
	"os"
	"strings"

	"github.com/gin-gonic/gin"
)

// Admin enforces admin-only access using a simple allowlist in env ADMIN_USERS (comma-separated usernames).
// It checks the user_name set by the Auth middleware.
func Admin() gin.HandlerFunc {
	return func(c *gin.Context) {
		// fetch allowed list from env; support wildcard ALL
		allowed := strings.TrimSpace(os.Getenv("ADMIN_USERS"))
		if strings.EqualFold(allowed, "ALL") || allowed == "*" {
			c.Next()
			return
		}
		userNameAny, ok := c.Get("user_name")
		if !ok {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "admin required"})
			return
		}
		userName, _ := userNameAny.(string)
		if userName == "" {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "admin required"})
			return
		}
		// split allowed usernames
		parts := strings.Split(allowed, ",")
		for _, p := range parts {
			if strings.EqualFold(strings.TrimSpace(p), userName) {
				c.Next()
				return
			}
		}
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "admin required"})
	}
}
