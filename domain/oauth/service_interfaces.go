package oauth

import (
	"context"
	"my-project/domain/model"
)

// Capability represents an internal high-level permission grouping which maps to provider scopes.
type Capability string

// Predefined capability names (expandable). These abstract provider-specific scopes:
// profile_basic  -> openid/email/profile basic identity info
// youtube_read   -> read-only access to YouTube account (list channel/videos)
// youtube_upload -> permission to upload new videos
// youtube_manage -> manage broader YouTube resources (metadata updates, etc.)
// youtube_secure -> elevated / force-ssl operations (sensitive endpoints)
const (
	CapabilityProfileBasic  Capability = "profile_basic"
	CapabilityYouTubeRead   Capability = "youtube_read"
	CapabilityYouTubeUpload Capability = "youtube_upload"
	CapabilityYouTubeManage Capability = "youtube_manage"
	CapabilityYouTubeSecure Capability = "youtube_secure"
)

// ProviderInfo returned for listing configured providers.
type ProviderInfo struct {
	Name         string       `json:"name"`
	Capabilities []Capability `json:"capabilities"`
	Enabled      bool         `json:"enabled"`
	AuthURL      string       `json:"auth_url,omitempty"`
	DocsURL      string       `json:"docs_url,omitempty"`
}

// BuildAuthURLRequest used internally between service and adapters.
type BuildAuthURLRequest struct {
	UserID        *int64
	Capabilities  []Capability
	RedirectAfter string
	Prompt        string
}

// GenerateAuthURLRequest external request passed to OAuthService.
type GenerateAuthURLRequest struct {
	Provider      string       `json:"provider"`
	UserID        *int64       `json:"user_id,omitempty"`
	Capabilities  []Capability `json:"capabilities"`
	RedirectAfter string       `json:"redirect_after,omitempty"`
	Prompt        string       `json:"prompt,omitempty"`
}

type GenerateAuthURLResponse struct {
	Provider string `json:"provider"`
	URL      string `json:"url"`
	State    string `json:"state"`
	Expires  int64  `json:"expires"`
}

// CallbackRequest represents the unified callback input.
type CallbackRequest struct {
	Provider string
	State    string
	Code     string
	Error    string
}

// AuthResult is the normalized output from a provider adapter after successful callback handling.
type AuthResult struct {
	Provider       string
	ProviderUserID string
	Email          string
	DisplayName    string
	AvatarURL      string
	Scopes         []string
	AccessToken    string
	RefreshToken   string
	ExpiresAtUnix  int64
	RawProfile     []byte
}

// AuthResponse is the final payload returned to the caller after callback orchestration.
type AuthResponse struct {
	UserID        int64        `json:"user_id"`
	JWT           string       `json:"jwt"`
	NewUser       bool         `json:"new_user"`
	Linked        bool         `json:"linked"`
	Provider      string       `json:"provider"`
	Capabilities  []Capability `json:"capabilities"`
	RedirectAfter string       `json:"redirect_after,omitempty"`
}

// ValidatedState is the decoded & verified state object.
type ValidatedState struct {
	Nonce         string
	Provider      string
	UserID        *int64
	Capabilities  []Capability
	RedirectAfter string
	IssuedAtUnix  int64
	ExpiresAtUnix int64
}

// OAuthProviderAdapter is the strategy each provider implements.
type OAuthProviderAdapter interface {
	Name() string
	Capabilities() []Capability
	BuildAuthURL(ctx context.Context, req BuildAuthURLRequest, internalState string) (string, error)
	HandleCallback(ctx context.Context, req CallbackRequest, state *ValidatedState) (*AuthResult, error)
	MapScopesToCapabilities(scopes []string) []Capability
	RefreshToken(ctx context.Context, token *model.OAuthToken) (*model.OAuthToken, error)
	Revoke(ctx context.Context, token *model.OAuthToken) error
}

// OAuthService exposes high-level orchestration actions.
type OAuthService interface {
	GetProviders(ctx context.Context) ([]ProviderInfo, error)
	GenerateAuthURL(ctx context.Context, req GenerateAuthURLRequest) (*GenerateAuthURLResponse, error)
	HandleCallback(ctx context.Context, req CallbackRequest) (*AuthResponse, error)
	RefreshIfNeeded(ctx context.Context, userID int64, provider string) error
	GetUserIdentities(ctx context.Context, userID int64) ([]UserIdentity, error)
	UnlinkIdentity(ctx context.Context, userID int64, provider string) error
}
