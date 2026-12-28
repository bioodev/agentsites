package httpapi

// Regresiones de las revisiones de la tanda 2 (docs/seguridad/revision-tanda2-*).

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentsites/internal/store"
)

// Borrar durante un deploy se llevaba la marca y el deploy recreaba el sitio
// privado sin ella: quedaba público.
func TestBorrarSitioConDeployEnCursoDa409(t *testing.T) {
	s := newTestServerFull(t)
	crearSitio(t, s, "secreto")
	ponerClave(t, s, "secreto")
	site, err := s.store.GetSite(t.Context(), "secreto")
	if err != nil {
		t.Fatal(err)
	}
	dep, err := s.store.StartDeployment(t.Context(), store.StartParams{SiteID: site.ID, Slug: site.Slug, Trigger: "upload"})
	if err != nil {
		t.Fatal(err)
	}
	quiero(t, do(t, s, "DELETE", "/api/v1/sites/secreto", nil), http.StatusConflict)
	if _, err := os.Stat(marca(s, "secreto")); err != nil {
		t.Fatal("el borrado rechazado quitó la marca")
	}
	if err := s.store.FinishDeployment(t.Context(), store.FinishParams{DeploymentID: dep.ID, Status: "failed"}); err != nil {
		t.Fatal(err)
	}
	quiero(t, do(t, s, "DELETE", "/api/v1/sites/secreto", nil), http.StatusNoContent)
}

// Borrar, poner y quitar la clave comparten el candado con el que se abre un
// deploy: ninguna puede intercalarse con otra.
func TestOperacionesSobreElSitioEsperanElCandado(t *testing.T) {
	s := newTestServerFull(t)
	crearSitio(t, s, "sitio")
	for _, c := range []struct{ metodo, ruta, cuerpo string }{
		{"PUT", "/api/v1/sites/sitio/password", `{"password":"` + claveDePrueba + `"}`},
		{"DELETE", "/api/v1/sites/sitio/password", ""},
		{"POST", "/api/v1/sites", `{"slug":"otro","source_type":"upload"}`},
		{"DELETE", "/api/v1/sites/sitio", ""},
	} {
		s.service.abrir.Lock()
		hecho := make(chan struct{})
		go func() {
			defer close(hecho)
			con(s, testToken, c.metodo, c.ruta, c.cuerpo)
		}()
		select {
		case <-hecho:
			t.Errorf("%s %s no esperó el candado", c.metodo, c.ruta)
		case <-time.After(time.Second):
		}
		s.service.abrir.Unlock()
		<-hecho
	}
}

// Un directorio donde va la marca hace fallar la escritura, también como root.
func estorbarMarca(t *testing.T, s *Server, slug string) {
	t.Helper()
	if err := os.MkdirAll(marca(s, slug), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestSiNoSePuedeMarcarNoSeGuardaLaClave(t *testing.T) {
	s := newTestServerFull(t)
	crearSitio(t, s, "sitio")
	estorbarMarca(t, s, "sitio")
	quiero(t, do(t, s, "PUT", "/api/v1/sites/sitio/password", map[string]string{"password": claveDePrueba}), 500)
	if rec := do(t, s, "GET", "/api/v1/sites/sitio", nil); strings.Contains(rec.Body.String(), `"private":true`) {
		t.Fatal("la API dice que es privado y no hay marca")
	}
}

func TestSiFallaLaBaseElSitioQuedaCerrado(t *testing.T) {
	s := newTestServerFull(t)
	crearSitio(t, s, "sitio")
	if _, err := s.store.DB().Exec(`CREATE TRIGGER romper BEFORE INSERT ON sites_secrets
		WHEN NEW.kind = 'password' BEGIN SELECT RAISE(ABORT, 'roto'); END`); err != nil {
		t.Fatal(err)
	}
	quiero(t, do(t, s, "PUT", "/api/v1/sites/sitio/password", map[string]string{"password": claveDePrueba}), 500)
	if _, err := os.Stat(marca(s, "sitio")); err != nil {
		t.Fatal("la marca debe quedar: ante la duda, cerrado")
	}
	quiero(t, acceso(s, "sitio", claveDePrueba, "1.1.1.1"), http.StatusForbidden)
}

// Restos de un borrado que falló en disco: el sitio nuevo no hereda la marca, y
// el contenido que era privado no vuelve a servirse ni se pierde.
func TestSitioNuevoApartaLosRestosDeUnoPrivado(t *testing.T) {
	s := newTestServerFull(t)
	viejo := filepath.Join(s.cfg.SitesDir, "reusado", "v", "1")
	if err := os.MkdirAll(viejo, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(viejo, "index.html"), []byte("reservado"), 0o644)
	os.WriteFile(marca(s, "reusado"), nil, 0o644)

	crearSitio(t, s, "reusado")

	for _, p := range []string{marca(s, "reusado"), viejo} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("sigue %s", p)
		}
	}
	guardados, _ := filepath.Glob(filepath.Join(s.cfg.SitesDir, ".huerfanos", "*", "v", "1", "index.html"))
	if len(guardados) != 1 {
		t.Errorf("restos apartados = %v", guardados)
	}
}

func TestSlugRepetidoNoTocaElSitioPrivado(t *testing.T) {
	s := newTestServerFull(t)
	crearSitio(t, s, "secreto")
	ponerClave(t, s, "secreto")
	quiero(t, do(t, s, "POST", "/api/v1/sites", map[string]string{"slug": "secreto", "source_type": "upload"}), 409)
	if _, err := os.Stat(marca(s, "secreto")); err != nil {
		t.Fatal("perdió la marca")
	}
}

func TestSubidaDevuelveOmitidosYAvisos(t *testing.T) {
	s := newTestServerFull(t)
	crearSitio(t, s, "sitio")
	rec := subir(t, s, testToken, "sitio", map[string]string{
		"index.html": "x", "ca.pem": "x", "app.js": `k="AKIA` + `ABCDEFGHIJKLMNOP"`,
	})
	quiero(t, rec, 201)
	var out struct{ Omitted, Warnings []string }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Omitted) != 1 || out.Omitted[0] != "ca.pem" || len(out.Warnings) != 1 || !strings.Contains(out.Warnings[0], "app.js") {
		t.Fatalf("respuesta = %s", rec.Body.String())
	}
	// Sin nada que decir, son listas vacías y no null.
	rec = subir(t, s, testToken, "sitio", map[string]string{"index.html": "x"})
	if c := rec.Body.String(); !strings.Contains(c, `"omitted":[]`) || !strings.Contains(c, `"warnings":[]`) {
		t.Fatalf("respuesta = %s", c)
	}
}

// En UTC pasa al año 10000, que no se puede volver a leer: rompía el listado.
func TestCaducidadFueraDeRango400(t *testing.T) {
	s := newTestServerFull(t)
	quiero(t, con(s, testToken, "POST", "/api/v1/tokens", `{"name":"a","expires_at":"9999-12-31T23:59:59-12:00"}`), 400)
	quiero(t, do(t, s, "GET", "/api/v1/tokens", nil), 200)
}

// Un sitio que no se puede marcar no tumba la API ni deja a los demás sin marca.
func TestUnaMarcaImposibleNoImpideArrancar(t *testing.T) {
	cfg := testConfig(t.TempDir())
	s, err := New(cfg, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	for _, slug := range []string{"a-roto", "b-sano"} {
		crearSitio(t, s, slug)
		ponerClave(t, s, slug)
		os.Remove(marca(s, slug))
	}
	estorbarMarca(t, s, "a-roto")
	s.Close()

	s, err = New(cfg, testLogger())
	if err != nil {
		t.Fatalf("no arrancó: %v", err)
	}
	defer s.Close()
	if _, err := os.Stat(marca(s, "b-sano")); err != nil {
		t.Error("el sitio sano quedó sin marca")
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/healthz", nil))
	quiero(t, rec, 200)
	if c := rec.Body.String(); !strings.Contains(c, `"warning"`) || strings.Contains(c, "a-roto") {
		t.Errorf("healthz = %s (debe avisar sin nombrar el sitio)", c)
	}
}

// Un token creado antes de reservar los nombres no puede pasar por el
// administrador en la auditoría.
func TestTokenAnteriorLlamadoAdminNoSuplantaEnLaAuditoria(t *testing.T) {
	s := newTestServerFull(t)
	crearSitio(t, s, "sitio")
	hash := sha256.Sum256([]byte("token-antiguo"))
	if _, err := s.store.DB().ExecContext(context.Background(),
		`INSERT INTO api_tokens (name, hash, created_at) VALUES ('admin', ?, '2026-10-01T00:00:00Z')`, hash[:]); err != nil {
		t.Fatal(err)
	}
	rec := subir(t, s, "token-antiguo", "sitio", map[string]string{"index.html": "x"})
	quiero(t, rec, 201)
	d, err := s.store.GetDeployment(t.Context(), idDeploy(t, rec))
	if err != nil || d.Actor != "agente:admin" {
		t.Fatalf("actor = %+v, %v", d, err)
	}
}
