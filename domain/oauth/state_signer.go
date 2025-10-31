package oauth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"
)

var ErrStateInvalid = errors.New("oauth: invalid state signature")
var ErrStateExpired = errors.New("oauth: state expired")

type rawState struct {
	Nonce         string       `json:"n"`
	Provider      string       `json:"p"`
	UserID        *int64       `json:"u,omitempty"`
	Capabilities  []Capability `json:"c,omitempty"`
	RedirectAfter string       `json:"r,omitempty"`
	IssuedAtUnix  int64        `json:"iat"`
	ExpiresAtUnix int64        `json:"exp"`
}

// SignState creates a compact state string: base64url(json).base64url(hmac)
func SignState(secret []byte, payload rawState) (string, error) {
	b, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	body := base64.RawURLEncoding.EncodeToString(b)
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(body))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return body + "." + sig, nil
}

// VerifyState verifies signature & expiry then returns ValidatedState
func VerifyState(secret []byte, state string) (*ValidatedState, error) {
	var body, sig string
	for i := 0; i < len(state); i++ { // simple split at first '.'
		if state[i] == '.' {
			body = state[:i]
			sig = state[i+1:]
			break
		}
	}
	if body == "" || sig == "" {
		return nil, ErrStateInvalid
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(body))
	expected := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(expected), []byte(sig)) {
		return nil, ErrStateInvalid
	}
	data, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return nil, ErrStateInvalid
	}
	var rs rawState
	if err := json.Unmarshal(data, &rs); err != nil {
		return nil, ErrStateInvalid
	}
	now := time.Now().Unix()
	if now > rs.ExpiresAtUnix {
		return nil, ErrStateExpired
	}
	return &ValidatedState{
		Nonce: rs.Nonce, Provider: rs.Provider, UserID: rs.UserID,
		Capabilities: rs.Capabilities, RedirectAfter: rs.RedirectAfter,
		IssuedAtUnix: rs.IssuedAtUnix, ExpiresAtUnix: rs.ExpiresAtUnix,
	}, nil
}
