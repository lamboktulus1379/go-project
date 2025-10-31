package model

import "time"

// YouTubeAccount represents a per-user stored YouTube OAuth connection.
// This is groundwork for multi-account support (each application user can
// connect their own YouTube channel). Tokens should be persisted encrypted
// in a real implementation; this in-project struct is storage-agnostic.
type YouTubeAccount struct {
	// AccountID uniquely identifies a stored YouTube account for a user (UUID string)
	AccountID    string `json:"account_id"`
	UserID       string `json:"user_id"`
	ChannelID    string `json:"channel_id"`
	ChannelTitle string `json:"channel_title"`
	// OwnerEmail stores the Google account email (if provided via OpenID/email scopes)
	OwnerEmail   string    `json:"owner_email"`
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	TokenExpiry  time.Time `json:"token_expiry"`
	Scopes       []string  `json:"scopes"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	// IsActive marks which account is currently selected for operations.
	IsActive bool `json:"is_active"`
}

// IsExpired returns true if the token is near or past expiry (5 minute buffer).
func (a *YouTubeAccount) IsExpired() bool {
	if a.TokenExpiry.IsZero() {
		return false
	}
	return time.Until(a.TokenExpiry) < 5*time.Minute
}
