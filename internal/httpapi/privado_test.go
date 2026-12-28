package httpapi

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const claveDePrueba = "una-clave-bien-larga"

func ponerClave(t *testing.T, s *Server, slug string) {
	t.Helper()
	quiero(t, do(t, s, "PUT", "/api/v1/sites/"+slug+"/password", map[string]string{"password": claveDePrueba}), 204)
}

// acceso imita la consulta que Caddy hace con forward_auth.
func acceso(s *Server, slug, clave, ip string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", "/_acceso/"+slug, nil)
	r.Header.Set("CF-Connecting-IP", ip)
	if clave != "" {
		r.SetBasicAuth("cualquiera", clave)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	return rec
}

func marca(s *Server, slug string) string {
	return filepath.Join(s.cfg.SitesDir, slug, ".privado")
}

func TestSitioPrivadoExigeClave(t *testing.T) {
	s := newTestServerFull(t)
	crearSitio(t, s, "secreto")
	ponerClave(t, s, "secreto")

	if _, err := os.Stat(marca(s, "secreto")); err != nil {
		t.Fatal("sin la marca, Caddy serviría el sitio sin preguntar")
	}
	rec := acceso(s, "secreto", "", "1.1.1.1")
	quiero(t, rec, http.StatusUnauthorized)
	if h := rec.Header().Get("WWW-Authenticate"); !strings.HasPrefix(h, `Basic realm="`) || !strings.Contains(h, "secreto") {
		t.Errorf("WWW-Authenticate = %q", h)
	}
	if h := rec.Header().Get("Cache-Control"); h != "private, no-store" {
		t.Errorf("Cache-Control = %q", h)
	}
	quiero(t, acceso(s, "secreto", "mala-mala-mala", "1.1.1.1"), 401)
	quiero(t, acceso(s, "secreto", claveDePrueba, "1.1.1.1"), http.StatusNoContent)
	if rec := do(t, s, "GET", "/api/v1/sites/secreto", nil); !strings.Contains(rec.Body.String(), `"private":true`) {
		t.Errorf("sitio = %s", rec.Body.String())
	}

	var guardado string
	if err := s.store.DB().QueryRow(`SELECT secret FROM sites_secrets WHERE kind = 'password'`).Scan(&guardado); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(guardado, claveDePrueba) || !strings.HasPrefix(guardado, "$2a$") {
		t.Errorf("se guardó %q", guardado)
	}
}

func TestSitioPrivadoFrenaClavesMalas(t *testing.T) {
	s := newTestServerFull(t)
	crearSitio(t, s, "secreto")
	ponerClave(t, s, "secreto")
	// Sin cabecera no cuenta: es el primer paso normal del navegador.
	for range 30 {
		quiero(t, acceso(s, "secreto", "", "1.1.1.1"), 401)
	}
	for range 10 {
		quiero(t, acceso(s, "secreto", "mala-mala-mala", "1.1.1.1"), 401)
	}
	rec := acceso(s, "secreto", "mala-mala-mala", "1.1.1.1")
	quiero(t, rec, http.StatusTooManyRequests)
	if rec.Header().Get("Retry-After") == "" {
		t.Error("falta Retry-After")
	}
}

func TestClaveSoloAdminYValidada(t *testing.T) {
	s := newTestServerFull(t)
	crearSitio(t, s, "sitio")
	agente := crearToken(t, s, "agente")
	for _, metodo := range []string{"PUT", "DELETE"} {
		quiero(t, con(s, agente, metodo, "/api/v1/sites/sitio/password", `{"password":"`+claveDePrueba+`"}`), 403)
	}
	quiero(t, do(t, s, "PUT", "/api/v1/sites/sitio/password", `{"password":"corta"}`), 400)
	quiero(t, do(t, s, "PUT", "/api/v1/sites/sitio/password", `no es json`), 400)
	quiero(t, do(t, s, "PUT", "/api/v1/sites/no-existe/password", `{"password":"`+claveDePrueba+`"}`), 404)
}

func TestQuitarClaveVuelvePublico(t *testing.T) {
	s := newTestServerFull(t)
	crearSitio(t, s, "sitio")
	ponerClave(t, s, "sitio")
	quiero(t, do(t, s, "DELETE", "/api/v1/sites/sitio/password", nil), 204)
	if _, err := os.Stat(marca(s, "sitio")); !os.IsNotExist(err) {
		t.Fatal("la marca sigue ahí")
	}
}

// Si queda una marca sin clave guardada (base restaurada, por ejemplo), no se
// abre el sitio.
func TestMarcaSinClaveNoDaAcceso(t *testing.T) {
	s := newTestServerFull(t)
	crearSitio(t, s, "sitio")
	quiero(t, acceso(s, "sitio", claveDePrueba, "1.1.1.1"), http.StatusForbidden)
	quiero(t, acceso(s, "no-existe", claveDePrueba, "1.1.1.1"), http.StatusForbidden)
}

func TestAlArrancarSeReponenLasMarcas(t *testing.T) {
	dir := t.TempDir()
	cfg := testConfig(dir)
	s, err := New(cfg, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	crearSitio(t, s, "secreto")
	ponerClave(t, s, "secreto")
	if err := os.RemoveAll(filepath.Join(cfg.SitesDir, "secreto")); err != nil {
		t.Fatal(err)
	}
	s.Close()

	s, err = New(cfg, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := os.Stat(marca(s, "secreto")); err != nil {
		t.Fatal("no se repuso la marca")
	}
}
