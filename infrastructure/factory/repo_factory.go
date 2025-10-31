package factory

import (
	"fmt"
	"os"
	"strings"

	"database/sql"

	"my-project/domain/repository"
	persistence "my-project/infrastructure/persistence"
)

// RepoFactory centralizes selection of repository implementations across backends.
// It currently supports MSSQL, Postgres, and in-memory for YouTube accounts.
//
// Provide DB handles you have initialized elsewhere; the factory does not create connections.
// If the selected backend DB is nil, it will fall back to in-memory with a clear error.
type RepoFactory struct {
	Postgres *sql.DB
	MSSQL    *sql.DB
}

// NewRepoFactoryFromEnv constructs a factory with provided DB handles.
func NewRepoFactoryFromEnv(pg *sql.DB, ms *sql.DB) *RepoFactory {
	return &RepoFactory{Postgres: pg, MSSQL: ms}
}

// SelectBackend returns the desired backend name based on an explicit prefer string
// or environment variables. Precedence:
//  1. prefer (if non-empty): "mssql" | "postgres" | "memory"
//  2. YOUTUBE_ACCOUNTS_BACKEND (case-insensitive)
//  3. YOUTUBE_ACCOUNTS_PREFER_MSSQL == "1" -> mssql
//  4. default: postgres
func (f *RepoFactory) SelectBackend(prefer string) string {
	if strings.TrimSpace(prefer) != "" {
		return strings.ToLower(strings.TrimSpace(prefer))
	}
	if v := strings.TrimSpace(os.Getenv("YOUTUBE_ACCOUNTS_BACKEND")); v != "" {
		return strings.ToLower(v)
	}
	if os.Getenv("YOUTUBE_ACCOUNTS_PREFER_MSSQL") == "1" {
		return "mssql"
	}
	return "postgres"
}

// YouTubeAccounts returns a repository implementation for the selected backend.
// If ensureSchema is true, it will attempt to ensure the required schema exists for SQL backends.
func (f *RepoFactory) YouTubeAccounts(prefer string, ensureSchema bool) (repository.IYouTubeAccountRepository, error) {
	backend := f.SelectBackend(prefer)
	// lightweight stdout log for visibility during startup/debug
	fmt.Printf("[RepoFactory] YouTubeAccounts backend=%s ensureSchema=%v\n", backend, ensureSchema)
	switch backend {
	case "mssql":
		if f.MSSQL == nil {
			// Fall back to memory with an explicit error
			return persistence.NewInMemoryYouTubeAccountRepository(), fmt.Errorf("MSSQL DB handle is nil; falling back to memory backend")
		}
		if ensureSchema {
			_ = persistence.EnsureYouTubeAccountSchemaMSSQL(f.MSSQL)
		}
		return persistence.NewYouTubeAccountRepositoryMSSQL(f.MSSQL), nil
	case "postgres", "postgresql", "pg":
		if f.Postgres == nil {
			return persistence.NewInMemoryYouTubeAccountRepository(), fmt.Errorf("Postgres DB handle is nil; falling back to memory backend")
		}
		if ensureSchema {
			_ = persistence.EnsureYouTubeAccountSchemaPostgres(f.Postgres)
		}
		return persistence.NewYouTubeAccountRepositoryPostgres(f.Postgres), nil
	case "memory", "inmemory", "in-memory":
		return persistence.NewInMemoryYouTubeAccountRepository(), nil
	default:
		// Unknown backend; prefer safe fallback
		return persistence.NewInMemoryYouTubeAccountRepository(), fmt.Errorf("unknown backend '%s'; using memory backend", backend)
	}
}
