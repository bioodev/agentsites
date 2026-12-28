package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// baseAnterior crea una base con el esquema previo a la tanda 2 y algunos datos.
func baseAnterior(t *testing.T) string {
	t.Helper()
	esquema, err := os.ReadFile("testdata/schema_v1.sql")
	if err != nil {
		t.Fatal(err)
	}
	ruta := filepath.Join(t.TempDir(), "agentsites.db")
	db, err := sql.Open("sqlite", "file:"+ruta)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	hash := sha256.Sum256([]byte("token-viejo"))
	for _, c := range []struct {
		q    string
		args []any
	}{
		{q: string(esquema)},
		{q: `INSERT INTO sites (slug, source_type, source_branch, subdir, created_at, created_by)
		     VALUES ('viejo','upload','main','dist','2026-10-01T00:00:00Z','api')`},
		{q: `INSERT INTO deployments (site_id, slug, status, trigger, started_at)
		     VALUES (1,'viejo','success','upload','2026-10-01T00:00:00Z')`},
		{q: `INSERT INTO api_tokens (name, hash, created_at) VALUES ('agente', ?, '2026-10-01T00:00:00Z')`,
			args: []any{hash[:]}},
	} {
		if _, err := db.Exec(c.q, c.args...); err != nil {
			t.Fatal(err)
		}
	}
	return ruta
}

func TestMigracionDesdeElEsquemaAnterior(t *testing.T) {
	ctx := context.Background()
	ruta := baseAnterior(t)

	// Dos aperturas: la segunda comprueba que migrar es idempotente.
	for i := range 2 {
		s, err := Open(ruta)
		if err != nil {
			t.Fatalf("apertura %d: %v", i, err)
		}
		tk, err := s.TokenVigente(ctx, sha256.Sum256([]byte("token-viejo")))
		if err != nil {
			t.Fatalf("el token anterior dejó de servir: %v", err)
		}
		if tk.Name != "agente" || tk.ExpiresAt != nil || len(tk.Sites) != 0 {
			t.Fatalf("token migrado = %+v", tk)
		}
		deps, err := s.ListDeployments(ctx, "viejo")
		if err != nil || len(deps) == 0 {
			t.Fatalf("historial = %v, %v", deps, err)
		}
		if ultimo := deps[len(deps)-1]; ultimo.Actor != "" {
			t.Fatalf("actor de un deploy anterior = %q", ultimo.Actor)
		}
		d, err := s.StartDeployment(ctx, StartParams{SiteID: 1, Slug: "viejo", Trigger: "api", Actor: "agente"})
		if err != nil {
			t.Fatal(err)
		}
		leido, err := s.GetDeployment(ctx, d.ID)
		if err != nil || leido.Actor != "agente" {
			t.Fatalf("actor = %+v, %v", leido, err)
		}
		s.Close()
	}
}

func TestTokenCaducadoNoSirve(t *testing.T) {
	ctx, s := context.Background(), newTestStore(t)
	pasado, futuro := time.Now().Add(-time.Minute), time.Now().Add(time.Hour)
	for nombre, caduca := range map[string]time.Time{"caducado": pasado, "vigente": futuro} {
		if err := s.CreateTokenCon(ctx, NewToken{Name: nombre, Hash: sha256.Sum256([]byte(nombre)), ExpiresAt: &caduca}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.TokenVigente(ctx, sha256.Sum256([]byte("caducado"))); !errors.Is(err, ErrNotFound) {
		t.Fatalf("caducado: %v", err)
	}
	if _, err := s.TokenVigente(ctx, sha256.Sum256([]byte("vigente"))); err != nil {
		t.Fatalf("vigente: %v", err)
	}
}

func TestTokenGuardaSusSitios(t *testing.T) {
	ctx, s := context.Background(), newTestStore(t)
	h := sha256.Sum256([]byte("x"))
	if err := s.CreateTokenCon(ctx, NewToken{Name: "x", Hash: h, Sites: []string{"uno", "dos"}}); err != nil {
		t.Fatal(err)
	}
	tk, err := s.TokenVigente(ctx, h)
	if err != nil || !slices.Equal(tk.Sites, []string{"uno", "dos"}) {
		t.Fatalf("token = %+v, %v", tk, err)
	}
	lista, err := s.ListTokens(ctx)
	if err != nil || !slices.Equal(lista[0].Sites, []string{"uno", "dos"}) {
		t.Fatalf("lista = %+v, %v", lista, err)
	}
}

func TestTokenSitioInvalidoONombreReservado(t *testing.T) {
	ctx, s := context.Background(), newTestStore(t)
	for _, n := range []NewToken{
		{Name: "x", Sites: []string{"Mal/Slug"}},
		{Name: "x", Sites: []string{""}},
		{Name: "admin"},
		{Name: "webhook"},
	} {
		if err := s.CreateTokenCon(ctx, n); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v, quiero ErrInvalid", n, err)
		}
	}
}

func TestBorrarSecretoYListarSitiosConSecreto(t *testing.T) {
	ctx, s := context.Background(), newTestStore(t)
	a := mustCreate(t, s, "a")
	mustCreate(t, s, "b")
	if err := s.SetSecret(ctx, a.ID, "password", "hash"); err != nil {
		t.Fatal(err)
	}
	slugs, err := s.SlugsConSecreto(ctx, "password")
	if err != nil || !slices.Equal(slugs, []string{"a"}) {
		t.Fatalf("slugs = %v, %v", slugs, err)
	}
	if err := s.DeleteSecret(ctx, a.ID, "password"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetSecret(ctx, a.ID, "password"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("tras borrar: %v", err)
	}
}
