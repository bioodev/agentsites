package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"testing"
	"time"
)

// consultaAnterior es la búsqueda del binario previo a la tanda 2: no sabe de
// caducidad ni de sitios.
const consultaAnterior = `SELECT COUNT(*) FROM api_tokens WHERE hash = ? AND revoked_at IS NULL`

// Al volver atrás, un token limitado tiene que dejar de entrar, no quedar libre.
func TestTokenLimitadoNoLoReconoceElBinarioAnterior(t *testing.T) {
	ctx, s := context.Background(), newTestStore(t)
	futuro := time.Now().Add(time.Hour)
	casos := []struct {
		token    NewToken
		anterior int
	}{
		{NewToken{Name: "libre"}, 1},
		{NewToken{Name: "con-caducidad", ExpiresAt: &futuro}, 0},
		{NewToken{Name: "con-sitios", Sites: []string{"uno"}}, 0},
	}
	for _, c := range casos {
		hash := sha256.Sum256([]byte(c.token.Name))
		c.token.Hash = hash
		if err := s.CreateTokenCon(ctx, c.token); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := s.DB().QueryRow(consultaAnterior, hash[:]).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != c.anterior {
			t.Errorf("%s: el binario anterior encuentra %d, quiero %d", c.token.Name, n, c.anterior)
		}
		if name, err := s.TokenActivo(ctx, hash); err != nil || name != c.token.Name {
			t.Errorf("%s: el binario nuevo no lo reconoce: %v", c.token.Name, err)
		}
	}
	if _, err := s.TokenActivo(ctx, sha256.Sum256([]byte("otro"))); !errors.Is(err, ErrNotFound) {
		t.Errorf("un token inexistente: %v", err)
	}
}

func TestCaducidadFueraDeRango(t *testing.T) {
	ctx, s := context.Background(), newTestStore(t)
	tarde := time.Date(9999, 12, 31, 23, 0, 0, 0, time.FixedZone("x", -12*3600))
	if err := s.CreateTokenCon(ctx, NewToken{Name: "a", ExpiresAt: &tarde}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v", err)
	}
}
