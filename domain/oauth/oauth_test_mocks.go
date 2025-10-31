package oauth

import (
	"context"
	"errors"
	"sync"
	"time"

	"my-project/domain/model"
)

// inMemoryIdentityRepo implements IdentityRepository for tests.
type inMemoryIdentityRepo struct {
	mu        sync.RWMutex
	byProvKey map[string]*UserIdentity           // provider|providerUserID -> identity
	byUser    map[int64]map[string]*UserIdentity // userID -> provider -> identity
}

func newInMemoryIdentityRepo() *inMemoryIdentityRepo {
	return &inMemoryIdentityRepo{byProvKey: make(map[string]*UserIdentity), byUser: make(map[int64]map[string]*UserIdentity)}
}

func (r *inMemoryIdentityRepo) key(provider, puid string) string { return provider + "|" + puid }

func (r *inMemoryIdentityRepo) Upsert(identity *UserIdentity) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if identity.UserID == 0 || identity.Provider == "" || identity.ProviderUserID == "" {
		return errors.New("invalid identity")
	}
	if identity.ID == 0 {
		identity.ID = int64(len(r.byProvKey) + 1)
	}
	identity.UpdatedAt = time.Now()
	if identity.CreatedAt.IsZero() {
		identity.CreatedAt = identity.UpdatedAt
	}
	r.byProvKey[r.key(identity.Provider, identity.ProviderUserID)] = identity
	if _, ok := r.byUser[identity.UserID]; !ok {
		r.byUser[identity.UserID] = make(map[string]*UserIdentity)
	}
	r.byUser[identity.UserID][identity.Provider] = identity
	return nil
}

func (r *inMemoryIdentityRepo) FindByProviderUser(provider, providerUserID string) (*UserIdentity, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if v, ok := r.byProvKey[r.key(provider, providerUserID)]; ok {
		cp := *v
		return &cp, nil
	}
	return nil, errors.New("not found")
}

func (r *inMemoryIdentityRepo) FindByUserAndProvider(userID int64, provider string) (*UserIdentity, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if m, ok := r.byUser[userID]; ok {
		if v, ok2 := m[provider]; ok2 {
			cp := *v
			return &cp, nil
		}
	}
	return nil, errors.New("not found")
}

func (r *inMemoryIdentityRepo) ListByUser(userID int64) ([]UserIdentity, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	m := r.byUser[userID]
	out := make([]UserIdentity, 0, len(m))
	for _, v := range m {
		out = append(out, *v)
	}
	return out, nil
}

func (r *inMemoryIdentityRepo) FindUserIDByEmail(email string) (*int64, error) {
	return nil, errors.New("not implemented")
}
func (r *inMemoryIdentityRepo) Delete(userID int64, provider string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if m, ok := r.byUser[userID]; ok {
		if ident, ok2 := m[provider]; ok2 {
			delete(r.byProvKey, r.key(provider, ident.ProviderUserID))
			delete(m, provider)
		}
	}
	return nil
}

// inMemoryUserRepo implements repository.IUser

type inMemoryUserRepo struct {
	mu     sync.RWMutex
	byID   map[int64]model.User
	byName map[string]model.User
	nextID int64
}

func newInMemoryUserRepo() *inMemoryUserRepo {
	return &inMemoryUserRepo{byID: make(map[int64]model.User), byName: make(map[string]model.User), nextID: 1}
}

func (r *inMemoryUserRepo) GetById(ctx context.Context, id int) (model.User, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if v, ok := r.byID[int64(id)]; ok {
		return v, nil
	}
	return model.User{}, errors.New("not found")
}
func (r *inMemoryUserRepo) GetByUserName(ctx context.Context, userName string) (model.User, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if v, ok := r.byName[userName]; ok {
		return v, nil
	}
	return model.User{}, errors.New("not found")
}
func (r *inMemoryUserRepo) CreateUser(ctx context.Context, user model.User) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if user.UserName == "" {
		return errors.New("missing username")
	}
	if _, exists := r.byName[user.UserName]; exists {
		return errors.New("duplicate username")
	}
	user.ID = r.nextID
	r.nextID++
	r.byID[user.ID] = user
	r.byName[user.UserName] = user
	return nil
}

// inMemoryTokenRepo implements TokenRepository

type inMemoryTokenRepo struct {
	mu    sync.RWMutex
	store []*model.OAuthToken
}

func newInMemoryTokenRepo() *inMemoryTokenRepo { return &inMemoryTokenRepo{} }

func (r *inMemoryTokenRepo) UpsertToken(ctx context.Context, t *model.OAuthToken) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	// naive append; test assertions can read last element
	r.store = append(r.store, t)
	return nil
}

func (r *inMemoryTokenRepo) GetToken(ctx context.Context, userID, platform string) (*model.OAuthToken, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for i := len(r.store) - 1; i >= 0; i-- { // search newest first
		if r.store[i].UserID == userID && r.store[i].Platform == platform {
			return r.store[i], nil
		}
	}
	return nil, errors.New("not found")
}

func (r *inMemoryTokenRepo) Last() *model.OAuthToken {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if len(r.store) == 0 {
		return nil
	}
	return r.store[len(r.store)-1]
}

// fakeAdapter for tests

type fakeAdapter struct {
	name         string
	buildURL     string
	caps         []Capability
	scopesToCaps map[string]Capability
	authResult   *AuthResult
	callbackErr  error
	// refreshResult optional token returned by RefreshToken for tests (nil => echo input)
	refreshResult *model.OAuthToken
	refreshErr    error
	refreshCalls  int
}

func newFakeAdapter(name string) *fakeAdapter {
	return &fakeAdapter{name: name, caps: []Capability{"profile_basic"}, scopesToCaps: map[string]Capability{"openid": "profile_basic"}}
}

func (f *fakeAdapter) Name() string               { return f.name }
func (f *fakeAdapter) Capabilities() []Capability { return f.caps }
func (f *fakeAdapter) BuildAuthURL(ctx context.Context, req BuildAuthURLRequest, internalState string) (string, error) {
	if f.buildURL != "" {
		return f.buildURL + "?state=" + internalState, nil
	}
	return "https://example.test/oauth/authorize?state=" + internalState, nil
}
func (f *fakeAdapter) HandleCallback(ctx context.Context, req CallbackRequest, state *ValidatedState) (*AuthResult, error) {
	if f.callbackErr != nil {
		return nil, f.callbackErr
	}
	if f.authResult != nil {
		return f.authResult, nil
	}
	return &AuthResult{Provider: f.name, ProviderUserID: "pu123", Email: "user@example.com", DisplayName: "User Ex", Scopes: []string{"openid"}, AccessToken: "at", RefreshToken: "rt", ExpiresAtUnix: time.Now().Add(1 * time.Hour).Unix()}, nil
}
func (f *fakeAdapter) MapScopesToCapabilities(scopes []string) []Capability {
	res := []Capability{}
	for _, s := range scopes {
		if c, ok := f.scopesToCaps[s]; ok {
			res = append(res, c)
		}
	}
	return res
}
func (f *fakeAdapter) RefreshToken(ctx context.Context, token *model.OAuthToken) (*model.OAuthToken, error) {
	f.refreshCalls++
	if f.refreshErr != nil {
		return nil, f.refreshErr
	}
	if f.refreshResult != nil {
		return f.refreshResult, nil
	}
	return token, nil
}
func (f *fakeAdapter) Revoke(ctx context.Context, token *model.OAuthToken) error { return nil }
