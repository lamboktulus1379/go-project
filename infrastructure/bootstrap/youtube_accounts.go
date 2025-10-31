package bootstrap

import (
	"database/sql"
	"os"

	"my-project/domain/repository"
	"my-project/infrastructure/factory"
	"my-project/infrastructure/logger"
	httpHandler "my-project/interfaces/http"
)

// YouTubeAccountHandlers bundles the CRUD and Auth handlers for YouTube accounts
type YouTubeAccountHandlers struct {
	CRUD httpHandler.IYouTubeAccountCRUDHandler
	Auth httpHandler.IYouTubeAuthHandler
	Repo repository.IYouTubeAccountRepository
}

// BuildYouTubeAccountHandlers constructs repo and handlers using RepoFactory.
// preferBackend: optional explicit backend ("postgres" | "mssql" | "memory").
// ensureSchema: when true, the factory will attempt to ensure SQL schema.
func BuildYouTubeAccountHandlers(psql *sql.DB, mssql *sql.DB, preferBackend string, ensureSchema bool) *YouTubeAccountHandlers {
	// Allow env override if preferBackend is empty
	if preferBackend == "" {
		preferBackend = os.Getenv("YOUTUBE_ACCOUNTS_BACKEND")
	}

	fac := factory.NewRepoFactoryFromEnv(psql, mssql)
	repo, err := fac.YouTubeAccounts(preferBackend, ensureSchema)
	if err != nil {
		logger.GetLogger().WithField("error", err).Warn("YouTubeAccounts factory fell back to memory")
	}

	auth, err := httpHandler.NewYouTubeAuthHandler(repo)
	if err != nil {
		logger.GetLogger().WithField("error", err).Warn("Failed initializing YouTubeAuthHandler")
		auth = nil
	}
	crud := httpHandler.NewYouTubeAccountCRUDHandler(repo)

	return &YouTubeAccountHandlers{CRUD: crud, Auth: auth, Repo: repo}
}
