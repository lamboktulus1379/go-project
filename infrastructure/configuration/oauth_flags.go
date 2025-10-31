package configuration

import (
	"net/url"
	"os"
	"strings"
	"sync"
)

var unifiedOnce sync.Once
var unifiedCached bool

// UnifiedOAuthEnabled returns true when the unified OAuth endpoints should be
// registered. It honours the OAUTH_UNIFIED_ENABLED flag when provided, but
// falls back to auto-detection when the necessary Google credentials are
// present. This keeps local setups working even when the flag is omitted.
func UnifiedOAuthEnabled() bool {
	unifiedOnce.Do(func() {
		unifiedCached = resolveUnifiedOAuth()
	})
	return unifiedCached
}

func resolveUnifiedOAuth() bool {
	flagRaw := strings.TrimSpace(os.Getenv("OAUTH_UNIFIED_ENABLED"))
	if flagRaw != "" {
		switch strings.ToLower(flagRaw) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		}
	}
	// Derive redirect base from legacy env if necessary.
	ensureRedirectBaseFromLegacy()
	clientID := firstNonEmpty(
		os.Getenv("GOOGLE_CLIENT_ID"),
		os.Getenv("GOOGLE_OAUTH_CLIENT_ID"),
	)
	clientSecret := firstNonEmpty(
		os.Getenv("GOOGLE_CLIENT_SECRET"),
		os.Getenv("GOOGLE_OAUTH_CLIENT_SECRET"),
	)
	redirectBase := strings.TrimSpace(os.Getenv("OAUTH_REDIRECT_BASE"))
	if redirectBase == "" {
		redirectBase = ensureRedirectBaseFromLegacy()
	}
	if clientID != "" && clientSecret != "" && redirectBase != "" {
		// Cache the derived state so downstream callers see the flag as enabled.
		_ = os.Setenv("OAUTH_UNIFIED_ENABLED", "true")
		return true
	}
	return false
}

func ensureRedirectBaseFromLegacy() string {
	if base := strings.TrimSpace(os.Getenv("OAUTH_REDIRECT_BASE")); base != "" {
		return base
	}
	legacy := firstNonEmpty(
		os.Getenv("GOOGLE_OAUTH_REDIRECT_URL"),
		os.Getenv("GOOGLE_REDIRECT_URL"),
	)
	if legacy == "" {
		return ""
	}
	u, err := url.Parse(legacy)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	u.Path = ""
	u.RawQuery = ""
	u.Fragment = ""
	base := strings.TrimRight(u.String(), "/")
	if base != "" {
		_ = os.Setenv("OAUTH_REDIRECT_BASE", base)
	}
	return base
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
