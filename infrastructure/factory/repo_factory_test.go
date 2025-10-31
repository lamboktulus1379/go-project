package factory

import (
	"database/sql"
	"testing"
)

func newTestFactory() *RepoFactory {
	// No DB handles needed to test SelectBackend precedence
	return NewRepoFactoryFromEnv((*sql.DB)(nil), (*sql.DB)(nil))
}

func TestSelectBackend_UsesPreferArgument(t *testing.T) {
	t.Setenv("YOUTUBE_ACCOUNTS_BACKEND", "postgres")
	fac := newTestFactory()
	got := fac.SelectBackend("memory")
	if got != "memory" {
		t.Fatalf("expected prefer argument to win; want memory, got %s", got)
	}
}

func TestSelectBackend_UsesEnvBackend(t *testing.T) {
	t.Setenv("YOUTUBE_ACCOUNTS_BACKEND", "mssql")
	fac := newTestFactory()
	got := fac.SelectBackend("")
	if got != "mssql" {
		t.Fatalf("expected env backend to win; want mssql, got %s", got)
	}
}

func TestSelectBackend_UsesPreferMSSQLFlag(t *testing.T) {
	t.Setenv("YOUTUBE_ACCOUNTS_BACKEND", "")
	t.Setenv("YOUTUBE_ACCOUNTS_PREFER_MSSQL", "1")
	fac := newTestFactory()
	got := fac.SelectBackend("")
	if got != "mssql" {
		t.Fatalf("expected MSSQL when prefer flag set; got %s", got)
	}
}

func TestSelectBackend_DefaultsToPostgres(t *testing.T) {
	t.Setenv("YOUTUBE_ACCOUNTS_BACKEND", "")
	t.Setenv("YOUTUBE_ACCOUNTS_PREFER_MSSQL", "")
	fac := newTestFactory()
	got := fac.SelectBackend("")
	if got != "postgres" {
		t.Fatalf("expected default backend postgres; got %s", got)
	}
}
