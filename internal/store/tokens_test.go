package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func storeDeTokens(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestCrearYBuscarToken(t *testing.T) {
	s, ctx := storeDeTokens(t), context.Background()
	h := sha256.Sum256([]byte("uno"))
	if err := s.CreateToken(ctx, "agente", h); err != nil {
		t.Fatal(err)
	}
	name, err := s.TokenActivo(ctx, h)
	if err != nil || name != "agente" {
		t.Fatalf("TokenActivo = %q, %v", name, err)
	}
	lista, err := s.ListTokens(ctx)
	if err != nil || len(lista) != 1 || lista[0].RevokedAt != nil || lista[0].CreatedAt.IsZero() {
		t.Fatalf("ListTokens = %+v, %v", lista, err)
	}
}

func TestRevocadoNoSirve(t *testing.T) {
	s, ctx := storeDeTokens(t), context.Background()
	h := sha256.Sum256([]byte("uno"))
	if err := s.CreateToken(ctx, "agente", h); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeToken(ctx, "agente"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TokenActivo(ctx, h); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revocado: err = %v", err)
	}
	if err := s.RevokeToken(ctx, "agente"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revocar dos veces: err = %v", err)
	}
}

func TestNombreRepetidoActivo(t *testing.T) {
	s, ctx := storeDeTokens(t), context.Background()
	if err := s.CreateToken(ctx, "agente", sha256.Sum256([]byte("a"))); err != nil {
		t.Fatal(err)
	}
	err := s.CreateToken(ctx, "agente", sha256.Sum256([]byte("b")))
	if !errors.Is(err, ErrTokenTaken) {
		t.Fatalf("err = %v", err)
	}
}

func TestNombreSeReusaTrasRevocar(t *testing.T) {
	s, ctx := storeDeTokens(t), context.Background()
	viejo, nuevo := sha256.Sum256([]byte("a")), sha256.Sum256([]byte("b"))
	if err := s.CreateToken(ctx, "agente", viejo); err != nil {
		t.Fatal(err)
	}
	if err := s.RevokeToken(ctx, "agente"); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateToken(ctx, "agente", nuevo); err != nil {
		t.Fatalf("reusar nombre: %v", err)
	}
	if _, err := s.TokenActivo(ctx, viejo); !errors.Is(err, ErrNotFound) {
		t.Fatalf("el viejo revivió: %v", err)
	}
}

func TestNombreInvalido(t *testing.T) {
	s, ctx := storeDeTokens(t), context.Background()
	for _, n := range []string{"", "con espacio", "-x", strings.Repeat("a", 41)} {
		if err := s.CreateToken(ctx, n, sha256.Sum256([]byte(n))); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: err = %v", n, err)
		}
	}
}
