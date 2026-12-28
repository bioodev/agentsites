package httpapi

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentsites/internal/config"
)

// Estos tests son de INTEGRACIÓN: necesitan AGENTSITES_TEST_GITEA_TOKEN y el repo
// de prueba (un repo propio con dist/). Se saltan sin token para que
// `go test ./...` siga verde en una máquina sin credenciales.
//
// Son los únicos que comprueban el ciclo ENTERO: POST /deploy -> 202 -> poll ->
// success -> el sitio existe en disco con el contenido del repo. Todo lo demás
// prueba piezas.

const (
	testRepo   = "https://gitea.example.com/acme/agentsites-test.git"
	testBranch = "main"
)

func integrationConfig(t *testing.T, dir string) *config.Config {
	token := os.Getenv("AGENTSITES_TEST_GITEA_TOKEN")
	if token == "" {
		t.Skip("AGENTSITES_TEST_GITEA_TOKEN no definido: test de integración omitido")
	}
	user := os.Getenv("AGENTSITES_TEST_GITEA_USER")
	if user == "" {
		user = "acme"
	}
	cfg := testConfig(dir)
	cfg.GiteaToken = token
	cfg.GiteaUser = user
	return cfg
}

// esperarDeploy sondea GET /deployments/{id} hasta que el deploy termina.
func esperarDeploy(t *testing.T, s *Server, id int64, timeout time.Duration) map[string]any {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var ultimo map[string]any
	for time.Now().Before(deadline) {
		rec := do(t, s, "GET", fmt.Sprintf("/api/v1/deployments/%d", id), nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET deploy = %d: %s", rec.Code, rec.Body.String())
		}
		ultimo = decode(t, rec)["deployment"].(map[string]any)
		status, _ := ultimo["status"].(string)
		if status != "running" {
			return ultimo
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("el deploy %d no terminó en %s (estado %v)", id, timeout, ultimo["status"])
	return nil
}

func TestIntegrationFullDeployCycle(t *testing.T) {
	dir := t.TempDir()
	cfg := integrationConfig(t, dir)
	s, err := New(cfg, testLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()

	// 1. Crear el sitio.
	rec := do(t, s, "POST", "/api/v1/sites", map[string]string{
		"slug": "pagina1", "source_url": testRepo, "branch": testBranch, "subdir": "dist",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("crear sitio = %d: %s", rec.Code, rec.Body.String())
	}
	creado := decode(t, rec)
	if creado["webhook"] == nil {
		t.Error("la creación debe devolver el webhook con su secreto")
	}

	// 2. Disparar el deploy: 202 con deployment_id.
	rec = do(t, s, "POST", "/api/v1/sites/pagina1/deploy", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("deploy = %d, quiero 202: %s", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	if loc == "" {
		t.Error("el 202 debe traer Location para poder seguir el deploy")
	}
	id := int64(decode(t, rec)["deployment_id"].(float64))
	if id == 0 {
		t.Fatal("deployment_id = 0")
	}

	// 3. Esperar a que termine.
	final := esperarDeploy(t, s, id, 90*time.Second)
	status, _ := final["status"].(string)
	if status != "success" {
		// El log explica por qué: es el propósito de /logs.
		recLogs := do(t, s, "GET", fmt.Sprintf("/api/v1/deployments/%d/logs", id), nil)
		t.Fatalf("deploy terminó en %q, quiero success\nlog:\n%s", status, recLogs.Body.String())
	}

	// 4. El sitio está en disco con el contenido del repo. No se comprueba un
	// texto concreto: los tests de integración comparten el repo de prueba y
	// otros pueden haber cambiando dist/ (el test de push lo hace a propósito).
	// Lo que importa es que lo publicado sea un index.html real, generado por el
	// clon, no un 404 ni un directorio vacío.
	idx := filepath.Join(cfg.SitesDir, "pagina1", "current", "index.html")
	b, err := os.ReadFile(idx)
	if err != nil {
		t.Fatalf("el sitio no está publicado: %v", err)
	}
	if !strings.Contains(string(b), "<!doctype html>") || !strings.Contains(string(b), "</h1>") {
		t.Errorf("el index publicado no parece el del repo de prueba: %q", b)
	}

	// 5. Los metadatos del deploy están completos.
	if final["version"] == nil {
		t.Error("version = null tras un deploy exitoso")
	}
	if final["size_bytes"] == nil || final["size_bytes"].(float64) <= 0 {
		t.Errorf("size_bytes = %v, debe medir el sitio", final["size_bytes"])
	}
	if final["commit_sha"] == nil || final["commit_sha"].(string) == "" {
		t.Error("commit_sha vacío: sin él el historial no dice qué se publicó")
	}
	// El enlace al commit debe ser https aunque la instancia declare http.
	if cu, _ := final["commit_url"].(string); !strings.HasPrefix(cu, "https://") {
		t.Errorf("commit_url = %q, debe ser https", cu)
	}
	if final["duration_ms"] == nil {
		t.Error("duration_ms = null: la duración se calcula al cerrar el deploy")
	}

	// 6. El log tiene la traza del deploy.
	rec = do(t, s, "GET", fmt.Sprintf("/api/v1/deployments/%d/logs", id), nil)
	log := rec.Body.String()
	for _, want := range []string{"conectando", "rama main", "clonado", "subdir dist", "publicado v1"} {
		if !strings.Contains(log, want) {
			t.Errorf("el log no menciona %q:\n%s", want, log)
		}
	}

	// 7. El sitio aparece en el listado con su versión actual.
	rec = do(t, s, "GET", "/api/v1/sites", nil)
	sites := decode(t, rec)["sites"].([]any)
	if len(sites) != 1 {
		t.Fatalf("sites = %d, quiero 1", len(sites))
	}
	s0 := sites[0].(map[string]any)
	if s0["current_version"] == nil || s0["current_version"].(float64) != 1 {
		t.Errorf("current_version = %v, quiero 1", s0["current_version"])
	}
	if s0["last_status"] != "success" {
		t.Errorf("last_status = %v, quiero success", s0["last_status"])
	}

	// 8. Un segundo deploy incrementa la versión.
	rec = do(t, s, "POST", "/api/v1/sites/pagina1/deploy", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("segundo deploy = %d", rec.Code)
	}
	id2 := int64(decode(t, rec)["deployment_id"].(float64))
	final2 := esperarDeploy(t, s, id2, 90*time.Second)
	if final2["status"] != "success" {
		t.Fatalf("segundo deploy: %v", final2)
	}
	if v := final2["version"]; v == nil || v.(float64) != 2 {
		t.Errorf("version del segundo deploy = %v, quiero 2", v)
	}

	// 9. Rollback a la v1.
	rec = do(t, s, "POST", "/api/v1/sites/pagina1/rollback", map[string]int{"version": 1})
	if rec.Code != http.StatusOK {
		t.Fatalf("rollback = %d: %s", rec.Code, rec.Body.String())
	}
	rec = do(t, s, "GET", "/api/v1/sites/pagina1/versions", nil)
	vers := decode(t, rec)
	if c := vers["current"].(float64); c != 1 {
		t.Errorf("current tras el rollback = %v, quiero 1", c)
	}
}

// Un deploy que falla debe quedar registrado como fallido, con su error, y NO
// cambiar lo que se sirve. Este es el test del invariante visto por la API.
func TestIntegrationFailedDeployIsRecordedAndSiteUnchanged(t *testing.T) {
	dir := t.TempDir()
	cfg := integrationConfig(t, dir)
	s, err := New(cfg, testLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()

	// Un sitio cuyo subdir no existe en el repo: el deploy falla.
	rec := do(t, s, "POST", "/api/v1/sites", map[string]string{
		"slug": "pagina1", "source_url": testRepo, "branch": testBranch, "subdir": "no-existe-este-subdir",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("crear sitio = %d: %s", rec.Code, rec.Body.String())
	}

	rec = do(t, s, "POST", "/api/v1/sites/pagina1/deploy", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("deploy = %d", rec.Code)
	}
	id := int64(decode(t, rec)["deployment_id"].(float64))
	final := esperarDeploy(t, s, id, 90*time.Second)

	if final["status"] != "failed" {
		t.Fatalf("status = %v, quiero failed: un subdir inexistente debe fallar, no publicar un sitio vacío", final["status"])
	}
	msg, _ := final["error"].(string)
	if !strings.Contains(msg, "no-existe-este-subdir") {
		t.Errorf("el error debe nombrar el subdir: %q", msg)
	}
	if final["version"] != nil {
		t.Errorf("un deploy fallido no debe tener versión: %v", final["version"])
	}
	// Y el sitio no existe en disco: nunca llegó a publicarse.
	if _, err := os.Stat(filepath.Join(cfg.SitesDir, "pagina1", "current")); err == nil {
		t.Error("current existe tras un deploy fallido: se publicaría un directorio vacío")
	}
	// Pero el historial sí lo registra, con su log.
	rec = do(t, s, "GET", "/api/v1/sites/pagina1/deployments", nil)
	deps := decode(t, rec)["deployments"].([]any)
	if len(deps) != 1 {
		t.Errorf("el historial tiene %d deploys, quiero 1 (el fallido también se registra)", len(deps))
	}
	rec = do(t, s, "GET", fmt.Sprintf("/api/v1/deployments/%d/logs", id), nil)
	if !strings.Contains(rec.Body.String(), "no existe en el repo") {
		t.Errorf("el log no explica el fallo:\n%s", rec.Body.String())
	}
}

// El 409: un deploy en curso bloquea al segundo. Con un clon real de ~6s, la
// ventana para verlo es real.
func TestIntegrationConcurrentDeployReturns409(t *testing.T) {
	dir := t.TempDir()
	cfg := integrationConfig(t, dir)
	s, err := New(cfg, testLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()

	do(t, s, "POST", "/api/v1/sites", map[string]string{
		"slug": "pagina1", "source_url": testRepo, "branch": testBranch, "subdir": "dist",
	})

	rec := do(t, s, "POST", "/api/v1/sites/pagina1/deploy", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("primer deploy = %d", rec.Code)
	}
	primero := int64(decode(t, rec)["deployment_id"].(float64))

	// Inmediatamente después, el segundo debe rebotar.
	rec2 := do(t, s, "POST", "/api/v1/sites/pagina1/deploy", nil)
	if rec2.Code != http.StatusConflict {
		t.Fatalf("segundo deploy = %d, quiero 409: %s", rec2.Code, rec2.Body.String())
	}
	body := decode(t, rec2)
	if code := body["error"].(map[string]any)["code"]; code != "deploy_running" {
		t.Errorf("error.code = %v, quiero deploy_running", code)
	}
	// El 409 debe decir cuál está corriendo, para que el cliente pueda observarlo.
	if body["deployment_id"] == nil || int64(body["deployment_id"].(float64)) != primero {
		t.Errorf("el 409 debe traer el deployment_id del que corre, no %v", body["deployment_id"])
	}

	// Y al terminar el primero, un tercero sí pasa.
	esperarDeploy(t, s, primero, 90*time.Second)
	rec3 := do(t, s, "POST", "/api/v1/sites/pagina1/deploy", nil)
	if rec3.Code != http.StatusAccepted {
		t.Errorf("con el primero terminado, un nuevo deploy = %d, quiero 202", rec3.Code)
	}
}

// Un token de Gitea inválido: el deploy falla, el sitio NO se publica, y el
// error NO contiene el token.
func TestIntegrationBadGiteaTokenFailsSafely(t *testing.T) {
	dir := t.TempDir()
	cfg := integrationConfig(t, dir)
	cfg.GiteaToken = "token-que-no-existe-12345678901234567890"
	s, err := New(cfg, testLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()

	do(t, s, "POST", "/api/v1/sites", map[string]string{
		"slug": "pagina1", "source_url": testRepo, "branch": testBranch, "subdir": "dist",
	})
	rec := do(t, s, "POST", "/api/v1/sites/pagina1/deploy", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("deploy = %d", rec.Code)
	}
	id := int64(decode(t, rec)["deployment_id"].(float64))
	final := esperarDeploy(t, s, id, 90*time.Second)

	if final["status"] != "failed" {
		t.Errorf("status = %v, quiero failed con un token inválido", final["status"])
	}
	// El token no puede aparecer ni en el error ni en el log.
	msg, _ := final["error"].(string)
	if strings.Contains(msg, cfg.GiteaToken) {
		t.Fatalf("el token se filtró al mensaje de error: %q", msg)
	}
	recLogs := do(t, s, "GET", fmt.Sprintf("/api/v1/deployments/%d/logs", id), nil)
	if strings.Contains(recLogs.Body.String(), cfg.GiteaToken) {
		t.Fatalf("el token se filtró al log:\n%s", recLogs.Body.String())
	}
	// Y el sitio no se publicó.
	if _, err := os.Stat(filepath.Join(cfg.SitesDir, "pagina1", "current")); err == nil {
		t.Error("current existe: se publicó un sitio con un clon fallido")
	}
}
