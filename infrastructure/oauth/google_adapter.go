package oauthinfra

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"my-project/domain/model"
	dom "my-project/domain/oauth"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// GoogleAdapter implements OAuthProviderAdapter for Google.
// This is a skeleton; actual token exchange & profile fetch logic will be migrated from existing handler.
type GoogleAdapter struct {
	clientID     string
	clientSecret string
	redirectBase string
	oauthConfig  *oauth2.Config
}

func NewGoogleAdapter() *GoogleAdapter {
	clientID := firstNonEmpty(os.Getenv("GOOGLE_CLIENT_ID"), os.Getenv("GOOGLE_OAUTH_CLIENT_ID"))
	clientSecret := firstNonEmpty(os.Getenv("GOOGLE_CLIENT_SECRET"), os.Getenv("GOOGLE_OAUTH_CLIENT_SECRET"))
	redirectBase := os.Getenv("OAUTH_REDIRECT_BASE")
	var cfg *oauth2.Config
	if clientID != "" && clientSecret != "" && redirectBase != "" {
		cfg = &oauth2.Config{
			ClientID:     clientID,
			ClientSecret: clientSecret,
			RedirectURL:  redirectBase + "/auth/oauth/callback",
			Scopes:       []string{"openid", "email", "profile"},
			Endpoint:     google.Endpoint,
		}
	}
	return &GoogleAdapter{clientID: clientID, clientSecret: clientSecret, redirectBase: redirectBase, oauthConfig: cfg}
}

func (g *GoogleAdapter) Name() string { return "google" }

func (g *GoogleAdapter) Capabilities() []dom.Capability {
	return []dom.Capability{
		dom.CapabilityProfileBasic,
		dom.CapabilityYouTubeRead,
		dom.CapabilityYouTubeUpload,
		dom.CapabilityYouTubeManage,
		dom.CapabilityYouTubeSecure,
	}
}

func (g *GoogleAdapter) BuildAuthURL(ctx context.Context, req dom.BuildAuthURLRequest, internalState string) (string, error) {
	if g.oauthConfig == nil {
		return "", errors.New("google_not_configured")
	}
	scopes := scopeFromCapabilities(req.Capabilities)
	if len(scopes) == 0 {
		// Default minimal identity scopes
		scopes = []string{"openid", "email", "profile"}
	} else {
		// Ensure identity scopes are present when requesting any YouTube scope.
		needsIdentity := false
		hasOpenID, hasEmail, hasProfile := false, false, false
		for _, s := range scopes {
			switch s {
			case "openid":
				hasOpenID = true
			case "email":
				hasEmail = true
			case "profile":
				hasProfile = true
			}
			if strings.HasPrefix(s, "https://www.googleapis.com/auth/youtube") {
				needsIdentity = true
			}
		}
		if needsIdentity {
			if !hasOpenID {
				scopes = append(scopes, "openid")
			}
			if !hasEmail {
				scopes = append(scopes, "email")
			}
			if !hasProfile {
				scopes = append(scopes, "profile")
			}
		}
	}
	u, _ := url.Parse("https://accounts.google.com/o/oauth2/v2/auth")
	q := u.Query()
	q.Set("client_id", g.clientID)
	q.Set("response_type", "code")
	q.Set("scope", strings.Join(scopes, " "))
	q.Set("redirect_uri", g.redirectBase+"/auth/oauth/callback")
	q.Set("state", internalState)
	q.Set("access_type", "offline")
	if req.Prompt != "" {
		q.Set("prompt", req.Prompt)
	} else {
		q.Set("prompt", "consent")
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (g *GoogleAdapter) HandleCallback(ctx context.Context, req dom.CallbackRequest, state *dom.ValidatedState) (*dom.AuthResult, error) {
	if g.oauthConfig == nil {
		return nil, errors.New("google_not_configured")
	}
	if req.Error != "" {
		return nil, fmt.Errorf("provider_error: %s", req.Error)
	}
	if req.Code == "" {
		return nil, errors.New("missing_code")
	}
	tok, err := g.oauthConfig.Exchange(ctx, req.Code)
	if err != nil {
		return nil, fmt.Errorf("exchange_failed: %w", err)
	}
	// userinfo
	client := g.oauthConfig.Client(ctx, tok)
	resp, err := client.Get("https://www.googleapis.com/oauth2/v3/userinfo")
	if err != nil {
		return nil, fmt.Errorf("userinfo_failed: %w", err)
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
		return nil, fmt.Errorf("userinfo_decode: %w", err)
	}
	if ui.Sub == "" {
		return nil, errors.New("missing_sub")
	}
	expiresUnix := int64(0)
	if tok.Expiry.After(time.Now()) {
		expiresUnix = tok.Expiry.Unix()
	}
	scopes := strings.Split(strings.TrimSpace(tok.Extra("scope").(string)), " ")
	if len(scopes) == 1 && scopes[0] == "" {
		scopes = []string{"openid", "email", "profile"}
	}
	rawProfile, _ := json.Marshal(ui)
	return &dom.AuthResult{
		Provider:       g.Name(),
		ProviderUserID: ui.Sub,
		Email:          ui.Email,
		DisplayName:    ui.Name,
		AvatarURL:      ui.Picture,
		Scopes:         scopes,
		AccessToken:    tok.AccessToken,
		RefreshToken:   tok.RefreshToken,
		ExpiresAtUnix:  expiresUnix,
		RawProfile:     rawProfile,
	}, nil
}

func (g *GoogleAdapter) MapScopesToCapabilities(scopes []string) []dom.Capability {
	out := map[dom.Capability]struct{}{}
	for _, s := range scopes {
		switch s {
		case "profile", "email", "openid":
			out[dom.CapabilityProfileBasic] = struct{}{}
		case "https://www.googleapis.com/auth/youtube.readonly":
			out[dom.CapabilityYouTubeRead] = struct{}{}
		case "https://www.googleapis.com/auth/youtube.upload":
			out[dom.CapabilityYouTubeUpload] = struct{}{}
		case "https://www.googleapis.com/auth/youtube":
			out[dom.CapabilityYouTubeManage] = struct{}{}
		case "https://www.googleapis.com/auth/youtube.force-ssl":
			out[dom.CapabilityYouTubeSecure] = struct{}{}
		}
	}
	res := make([]dom.Capability, 0, len(out))
	for k := range out {
		res = append(res, k)
	}
	return res
}

// scopeFromCapabilities rudimentary mapping; expand with more capabilities later
func scopeFromCapabilities(caps []dom.Capability) []string {
	base := map[string]struct{}{}
	for _, c := range caps {
		switch c {
		case dom.CapabilityProfileBasic:
			base["openid"], base["email"], base["profile"] = struct{}{}, struct{}{}, struct{}{}
		case dom.CapabilityYouTubeRead:
			base["https://www.googleapis.com/auth/youtube.readonly"] = struct{}{}
		case dom.CapabilityYouTubeUpload:
			base["https://www.googleapis.com/auth/youtube.upload"] = struct{}{}
		case dom.CapabilityYouTubeManage:
			base["https://www.googleapis.com/auth/youtube"] = struct{}{}
		case dom.CapabilityYouTubeSecure:
			base["https://www.googleapis.com/auth/youtube.force-ssl"] = struct{}{}
		}
	}
	// Ensure we always request offline access basics if any YouTube scope is requested without profile_basic? Optionally add openid/email/profile if absent.
	// If no scopes were added (edge case), default to minimal identity scopes.
	if len(base) == 0 {
		base["openid"], base["email"], base["profile"] = struct{}{}, struct{}{}, struct{}{}
	}
	out := make([]string, 0, len(base))
	for k := range base {
		out = append(out, k)
	}
	return out
}
func (g *GoogleAdapter) RefreshToken(ctx context.Context, token *model.OAuthToken) (*model.OAuthToken, error) {
	// TODO: Implement real refresh using Google's token endpoint.
	// Reference: https://developers.google.com/identity/protocols/oauth2/web-server#offline
	// POST https://oauth2.googleapis.com/token
	//   grant_type=refresh_token
	//   client_id=...
	//   client_secret=...
	//   refresh_token=...
	// Expected JSON response includes new access_token, expires_in, possibly new refresh_token.
	// For now, simply return the unchanged token.
	return token, nil
}
func (g *GoogleAdapter) Revoke(ctx context.Context, token *model.OAuthToken) error { return nil }

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
