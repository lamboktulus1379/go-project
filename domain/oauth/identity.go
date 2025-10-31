package oauth

import "time"

// UserIdentity domain model (decoupled from persistence implementation)
type UserIdentity struct {
	ID             int64
	UserID         int64
	Provider       string
	ProviderUserID string
	Email          *string
	Username       *string
	DisplayName    *string
	AvatarURL      *string
	RawProfile     []byte
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// IdentityRepository is the port for user identity persistence.
// Implementations: postgresIdentityRepository, mssqlIdentityRepository.
type IdentityRepository interface {
	Upsert(identity *UserIdentity) error
	FindByProviderUser(provider, providerUserID string) (*UserIdentity, error)
	FindByUserAndProvider(userID int64, provider string) (*UserIdentity, error)
	ListByUser(userID int64) ([]UserIdentity, error)
	FindUserIDByEmail(email string) (*int64, error)
	Delete(userID int64, provider string) error
}
