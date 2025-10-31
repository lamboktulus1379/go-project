package factory

import (
	"fmt"
	"strings"
)

// Provider defines a minimal interface; adapt or duplicate per provider domain (auth, data, etc.)
type Provider interface {
	Name() string
}

type ProviderCtor[T Provider] func() (T, error)

// ProviderFactory is a generic typed registry for providers implementing a shared interface.
// Example usage:
//
//	type AuthProvider interface { Provider; GetAuthURL(*gin.Context); ... }
//	var f = NewProviderFactory[AuthProvider]()
//	f.Register("google", func() (AuthProvider, error) { return NewGoogleOAuthHandler(...), nil })
//	p, _ := f.Get("google")
type ProviderFactory[T Provider] struct {
	ctors map[string]ProviderCtor[T]
}

func NewProviderFactory[T Provider]() *ProviderFactory[T] {
	return &ProviderFactory[T]{ctors: make(map[string]ProviderCtor[T])}
}

func (f *ProviderFactory[T]) Register(name string, ctor ProviderCtor[T]) {
	f.ctors[strings.ToLower(strings.TrimSpace(name))] = ctor
}

func (f *ProviderFactory[T]) Get(name string) (T, error) {
	var zero T
	ctor, ok := f.ctors[strings.ToLower(strings.TrimSpace(name))]
	if !ok {
		return zero, fmt.Errorf("unknown provider: %s", name)
	}
	return ctor()
}
