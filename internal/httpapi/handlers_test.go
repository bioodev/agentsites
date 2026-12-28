package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentsites/internal/config"
	"agentsites/internal/store"
)

// newTestServerFull construye un Server completo con directorio temporal, igual
// que en producción pero sin tocar rutas reales.
func newTestServerFull(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	cfg := testConfig(dir)
	s, err := New(cfg, testLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func testConfig(dir string) *config.Config {
	return &config.Config{
		Addr:           ":8080",
		BaseURL:        "https://sites.example.com",
		SitesDir:       filepath.Join(dir, "sites"),
		DBPath:         filepath.Join(dir, "data", "agentsites.db"),
		APIToken:       testToken,
		DocsEnabled:    true,
		MaxUploadBytes: 512 << 20,
		MaxSiteBytes:   2 << 30,
		MaxFileBytes:   20 << 20,
		WebhookMaxBody: 2 << 20,
		Retention:      90 * 24 * time.Hour,
		GiteaWebURL:    "https://gitea.example.com",
	}
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
}

// do hace una request autenticada al router completo.
func do(t *testing.T, s *Server, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body != nil {
		var raw []byte
		switch b := body.(type) {
		case string:
			raw = []byte(b)
		case []byte:
			raw = b
		default:
			var err error
			raw, err = json.Marshal(b)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
		}
		r = httptest.NewRequest(method, path, bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	r.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	return rec
}

var ipsDePrueba int

// doRaw hace una request sin tocar la autenticación (para probar el 401).
func doRaw(s *Server, method, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	// Una IP por llamada: estas pruebas miran el 401, no el límite de intentos.
	ipsDePrueba++
	r.Header.Set("CF-Connecting-IP", fmt.Sprintf("2001:db8:%x::1", ipsDePrueba))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	return rec
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("cuerpo no es JSON: %v\n%s", err, rec.Body.String())
	}
	return v
}

// --- sitios ---

func TestCreateSiteReturnsWebhookSecretOnce(t *testing.T) {
	s := newTestServerFull(t)
	rec := do(t, s, "POST", "/api/v1/sites", map[string]string{
		"slug":       "pagina1",
		"source_url": "https://gitea.example.com/OWNER/REPO.git",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, cuerpo = %s", rec.Code, rec.Body.String())
	}
	body := decode(t, rec)

	// El secreto del webhook viene aquí y solo aquí.
	wh, ok := body["webhook"].(map[string]any)
	if !ok {
		t.Fatalf("la respuesta debe traer el webhook: %v", body)
	}
	sec, _ := wh["secret"].(string)
	if !strings.HasPrefix(sec, "whsec_") {
		t.Errorf("el secreto debe empezar por whsec_, es %q", sec)
	}
	if len(sec) < 40 {
		t.Errorf("el secreto es demasiado corto: %d caracteres", len(sec))
	}

	// Y al leer el sitio NO vuelve a aparecer.
	rec2 := do(t, s, "GET", "/api/v1/sites/pagina1", nil)
	if rec2.Code != http.StatusOK {
		t.Fatalf("GET sitio = %d", rec2.Code)
	}
	if strings.Contains(rec2.Body.String(), sec) {
		t.Error("el secreto aparece en GET /sites/{slug}: solo debe-devolverse en la creación")
	}
}

func TestCreateSiteAppliesDefaults(t *testing.T) {
	s := newTestServerFull(t)
	rec := do(t, s, "POST", "/api/v1/sites", map[string]string{
		"slug":       "pagina1",
		"source_url": "https://gitea.example.com/OWNER/REPO.git",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	body := decode(t, rec)
	site := body["site"].(map[string]any)
	if site["subdir"] != "dist" {
		t.Errorf("subdir por defecto = %v, quiero dist", site["subdir"])
	}
	if site["source_branch"] != "main" {
		t.Errorf("source_branch por defecto = %v, quiero main", site["source_branch"])
	}
	if site["source_type"] != "gitea" {
		t.Errorf("source_type por defecto = %v, quiero gitea", site["source_type"])
	}
	if site["url"] != "https://sites.example.com/pagina1/" {
		t.Errorf("url = %v", site["url"])
	}
}

func TestCreateSiteRejectsDuplicateWith409(t *testing.T) {
	s := newTestServerFull(t)
	body := map[string]string{"slug": "pagina1", "source_url": "https://gitea.example.com/o/r.git"}
	if rec := do(t, s, "POST", "/api/v1/sites", body); rec.Code != http.StatusCreated {
		t.Fatalf("primera creación = %d", rec.Code)
	}
	rec := do(t, s, "POST", "/api/v1/sites", body)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, quiero 409: %s", rec.Code, rec.Body.String())
	}
	if code := decode(t, rec)["error"].(map[string]any)["code"]; code != "slug_taken" {
		t.Errorf("error.code = %v, quiero slug_taken", code)
	}
}

func TestCreateSiteRejectsBadInput(t *testing.T) {
	s := newTestServerFull(t)
	casos := []struct {
		nombre string
		body   any
		status int
	}{
		{"slug con barra", map[string]string{"slug": "a/b", "source_url": "https://x/y.git"}, 400},
		{"slug con ..", map[string]string{"slug": "../etc", "source_url": "https://x/y.git"}, 400},
		{"url file://", map[string]string{"slug": "pagina1", "source_url": "file:///etc"}, 400},
		{"url con ext::", map[string]string{"slug": "pagina1", "source_url": "ext::sh -c id"}, 400},
		{"sin slug", map[string]string{"source_url": "https://x/y.git"}, 400},
		{"subdir con ..", map[string]string{"slug": "pagina1", "source_url": "https://x/y.git", "subdir": "../fuera"}, 400},
		{"JSON roto", "{no es json", 400},
		{"source_type github", map[string]string{"slug": "pagina1", "source_url": "https://x/y.git", "source_type": "github"}, 400},
	}
	for _, c := range casos {
		rec := do(t, s, "POST", "/api/v1/sites", c.body)
		if rec.Code != c.status {
			t.Errorf("%s: status = %d, quiero %d (cuerpo %s)", c.nombre, rec.Code, c.status, rec.Body.String())
		}
	}
}

func TestListSitesEmpty(t *testing.T) {
	s := newTestServerFull(t)
	rec := do(t, s, "GET", "/api/v1/sites", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	sites := decode(t, rec)["sites"].([]any)
	if len(sites) != 0 {
		t.Errorf("sites = %d, quiero 0 (una lista recién creada debe ser [], no null)", len(sites))
	}
}

func TestGetSiteNotFound(t *testing.T) {
	s := newTestServerFull(t)
	rec := do(t, s, "GET", "/api/v1/sites/noexiste", nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, quiero 404", rec.Code)
	}
	if code := decode(t, rec)["error"].(map[string]any)["code"]; code != "site_not_found" {
		t.Errorf("error.code = %v", code)
	}
}

func TestDeleteSite(t *testing.T) {
	s := newTestServerFull(t)
	do(t, s, "POST", "/api/v1/sites", map[string]string{"slug": "pagina1", "source_url": "https://x/y.git"})

	// Crear un directorio del sitio para que el borrado tenga algo que quitar.
	sitio := filepath.Join(s.cfg.SitesDir, "pagina1", "v", "1")
	os.MkdirAll(sitio, 0o755)
	os.WriteFile(filepath.Join(sitio, "index.html"), []byte("x"), 0o644)

	rec := do(t, s, "DELETE", "/api/v1/sites/pagina1", nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, quiero 204: %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(s.cfg.SitesDir, "pagina1")); err == nil {
		t.Error("el directorio del sitio sigue en disco tras el borrado")
	}
	if rec := do(t, s, "GET", "/api/v1/sites/pagina1", nil); rec.Code != http.StatusNotFound {
		t.Error("el sitio sigue en la base tras el borrado")
	}
}

func TestDeleteSiteTwiceIs404(t *testing.T) {
	s := newTestServerFull(t)
	do(t, s, "POST", "/api/v1/sites", map[string]string{"slug": "pagina1", "source_url": "https://x/y.git"})
	do(t, s, "DELETE", "/api/v1/sites/pagina1", nil)
	if rec := do(t, s, "DELETE", "/api/v1/sites/pagina1", nil); rec.Code != http.StatusNotFound {
		t.Errorf("borrar dos veces = %d, quiero 404", rec.Code)
	}
}

// --- deploy ---

// El camino sin Gitea: un sitio de tipo upload no se despliega, y el error tiene
// que decirlo sininerar un stack trace.
func TestDeployWithoutGiteaIsRefusedClearly(t *testing.T) {
	s := newTestServerFull(t) // sin GiteaToken
	do(t, s, "POST", "/api/v1/sites", map[string]string{"slug": "pagina1", "source_url": "https://x/y.git"})

	rec := do(t, s, "POST", "/api/v1/sites/pagina1/deploy", nil)
	if rec.Code != http.StatusServiceUnavailable && rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, quiero 503 o 400: %s", rec.Code, rec.Body.String())
	}
	msg := decode(t, rec)["error"].(map[string]any)["message"].(string)
	if !strings.Contains(msg, "Gitea") && !strings.Contains(msg, "GITEA") {
		t.Errorf("el mensaje debe mencionar Gitea: %q", msg)
	}
}

func TestDeployOfMissingSiteIs404(t *testing.T) {
	s := newTestServerFull(t)
	rec := do(t, s, "POST", "/api/v1/sites/noexiste/deploy", nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, quiero 404", rec.Code)
	}
}

func TestGetDeploymentNotFound(t *testing.T) {
	s := newTestServerFull(t)
	rec := do(t, s, "GET", "/api/v1/deployments/999", nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, quiero 404", rec.Code)
	}
}

func TestGetDeploymentRejectsNonNumericID(t *testing.T) {
	s := newTestServerFull(t)
	// Con el patrón de rutas de Go 1.22, "abc" llega al handler como slug.
	rec := do(t, s, "GET", "/api/v1/deployments/abc", nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, quiero 400 para un id no numérico", rec.Code)
	}
}

func TestRollbackValidation(t *testing.T) {
	s := newTestServerFull(t)
	do(t, s, "POST", "/api/v1/sites", map[string]string{"slug": "pagina1", "source_url": "https://x/y.git"})

	// versión 0 o negativa
	for _, v := range []int{0, -1} {
		rec := do(t, s, "POST", "/api/v1/sites/pagina1/rollback", map[string]int{"version": v})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("rollback a %d = %d, quiero 400", v, rec.Code)
		}
	}
	// JSON roto
	if rec := do(t, s, "POST", "/api/v1/sites/pagina1/rollback", "{roto"); rec.Code != http.StatusBadRequest {
		t.Errorf("rollback con JSON roto = %d, quiero 400", rec.Code)
	}
	// sitio inexistente
	rec := do(t, s, "POST", "/api/v1/sites/noexiste/rollback", map[string]int{"version": 1})
	if rec.Code != http.StatusNotFound {
		t.Errorf("rollback de sitio inexistente = %d, quiero 404", rec.Code)
	}
	// versión que no existe
	rec = do(t, s, "POST", "/api/v1/sites/pagina1/rollback", map[string]int{"version": 7})
	if rec.Code != http.StatusNotFound {
		t.Errorf("rollback a versión inexistente = %d, quiero 404: %s", rec.Code, rec.Body.String())
	}
}

// El log en text/plain: en la imagen scratch no hay cat ni shell, así que un
// docker exec no puede leer el log de un deploy. Con texto plano, un curl lo
// muestra y una CLI lo imprime sin parsear.
func TestDeploymentLogsContent(t *testing.T) {
	s := newTestServerFull(t)
	site, _ := s.store.CreateSite(t.Context(), store.NewSiteParams{
		Slug: "pagina1", SourceType: "gitea", SourceURL: "https://x/y.git",
		Subdir: "dist", MaxVersions: 5, CreatedBy: "api",
	})
	dep, _ := s.store.StartDeployment(t.Context(), store.StartParams{
		SiteID: site.ID, Slug: "pagina1", Trigger: "api",
	})
	s.store.AddEvent(t.Context(), dep.ID, site.ID, "pagina1", "info", "clonando repo")
	s.store.AddEvent(t.Context(), dep.ID, site.ID, "pagina1", "error", "el subdir no existe")
	s.store.FinishDeployment(t.Context(), store.FinishParams{
		DeploymentID: dep.ID, Status: "failed", Error: "el subdir 'dist' no existe",
	})

	rec := do(t, s, "GET", fmt.Sprintf("/api/v1/deployments/%d/logs", dep.ID), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("Content-Type = %q, quiero text/plain (razón: sin shell en scratch, hay que poder leerlo con curl)", ct)
	}
	cuerpo := rec.Body.String()
	for _, want := range []string{"deploy ", "pagina1", "clonando repo", "el subdir no existe", "error:"} {
		if !strings.Contains(cuerpo, want) {
			t.Errorf("el log no contiene %q:\n%s", want, cuerpo)
		}
	}
}

// La API entera exige token. El middleware ya lo comprueba, pero un handler
// nuevo registrado sin cuidado podría abrir un agujero.
func TestAllAPIEndpointsRequireToken(t *testing.T) {
	s := newTestServerFull(t)
	do(t, s, "POST", "/api/v1/sites", map[string]string{"slug": "pagina1", "source_url": "https://x/y.git"})

	endpoints := []struct{ method, path string }{
		{"GET", "/api/v1/sites"},
		{"POST", "/api/v1/sites"},
		{"GET", "/api/v1/sites/pagina1"},
		{"DELETE", "/api/v1/sites/pagina1"},
		{"POST", "/api/v1/sites/pagina1/deploy"},
		{"POST", "/api/v1/sites/pagina1/upload"},
		{"GET", "/api/v1/sites/pagina1/deployments"},
		{"POST", "/api/v1/sites/pagina1/rollback"},
		{"GET", "/api/v1/sites/pagina1/versions"},
		{"GET", "/api/v1/deployments/1"},
		{"GET", "/api/v1/deployments/1/logs"},
	}
	for _, e := range endpoints {
		rec := doRaw(s, e.method, e.path)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s sin token = %d, quiero 401", e.method, e.path, rec.Code)
		}
	}
}

func TestHealthzChecksDatabase(t *testing.T) {
	s := newTestServerFull(t)
	rec := doRaw(s, "GET", "/healthz")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	// Con la base cerrada, healthz debe degradarse en vez de mentir.
	s.store.Close()
	rec = doRaw(s, "GET", "/healthz")
	if rec.Code == http.StatusOK {
		t.Error("healthz dice ok con la base cerrada: el orquestador no lo reiniciaría")
	}
}
