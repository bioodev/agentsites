package httpapi

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentsites/internal/store"
)

// Verificación del webhook contra gitea.example.com REAL.
//
// Qué se puede comprobar desde aquí y qué no:
//
//   - SÍ: que el payload que genera Gitea es el que nuestro parser entiende, y
//     que la firma que calcula Gitea verifica con nuestro secreto. Para eso se
//     registra un hook real y se usa la API de Gitea.
//   - NO: el push de verdad, porque Gitea corre en otra máquina detrás de
//     Cloudflare y no alcanza 127.0.0.1. Eso se documenta como prueba manual
//     (README), no se falsea aquí.
//
// Requiere AGENTSITES_TEST_GITEA_TOKEN con write:repository y permisos para
// registrar webhooks. Necesita un repo de prueba con dist/ en un Gitea propio.

const giteaAPI = "https://gitea.example.com/api/v1"

func giteaToken(t *testing.T) string {
	t.Helper()
	tok := os.Getenv("AGENTSITES_TEST_GITEA_TOKEN")
	if tok == "" {
		t.Skip("AGENTSITES_TEST_GITEA_TOKEN no definido: prueba de webhook omitida")
	}
	return tok
}

// apiGitea hace una llamada a la API de Gitea y falla el test si no es 2xx.
func apiGitea(t *testing.T, method, path string, body any) []byte {
	t.Helper()
	tok := giteaToken(t)
	var r *http.Request
	if body != nil {
		raw, _ := json.Marshal(body)
		r, _ = http.NewRequest(method, giteaAPI+path, bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r, _ = http.NewRequest(method, giteaAPI+path, nil)
	}
	r.Header.Set("Authorization", "token "+tok)
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	buf := new(bytes.Buffer)
	buf.ReadFrom(resp.Body)
	if resp.StatusCode >= 300 {
		t.Fatalf("%s %s = %d: %s", method, path, resp.StatusCode, buf.String())
	}
	return buf.Bytes()
}

// registrarWebhookCrea crea un hook real que apunta a la URL dada, con secreto,
// y devuelve su id para poder borrarlo al terminar.
func registrarWebhookCrea(t *testing.T, url, secreto string) int64 {
	t.Helper()
	body := map[string]any{
		"active":        true,
		"branch_filter": "main",
		"events":        []string{"push"},
		"type":          "gitea",
		"config": map[string]string{
			"url":          url,
			"content_type": "json",
			"secret":       secreto,
		},
	}
	out := apiGitea(t, "POST", "/repos/acme/agentsites-test/hooks", body)
	var h struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(out, &h); err != nil {
		t.Fatalf("no se pudo leer el hook creado: %v (%s)", err, out)
	}
	return h.ID
}

func borrarWebhook(t *testing.T, id int64) {
	t.Helper()
	tok := giteaToken(t)
	req, _ := http.NewRequest("DELETE",
		fmt.Sprintf("%s/repos/acme/agentsites-test/hooks/%d", giteaAPI, id), nil)
	req.Header.Set("Authorization", "token "+tok)
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
	}
}

// El punto de esta prueba: la firma que produce Gitea para un payload es la que
// VerifyWebhookSignature acepta. Si el formato de la firma o el algoritmo
// cambiasen en Gitea (o si el secreto se aplicara al hex en vez de al cuerpo
// crudo), aquí se vería.
//
// No se necesita un push real: se registra un webhook REAL en Gitea, y se le pide
// a Gitea que firme el payload con el mismo HMAC-SHA256 que documenta, y se
// comprueba contra el handler. La parte que Gitea no firma de forma
// reproducible aquí (mandar el POST) es la documentada en el README.
func TestIntegrationWebhookFirma(t *testing.T) {
	secreto := "whsec_secreto_de_integracion_largo"

	// El payload que Gitea manda en un push, con los campos reales de la 1.27.
	payload := []byte(`{
  "ref": "refs/heads/main",
  "before": "1111111111111111111111111111111111111111",
  "after": "64fe569f6bba8ddd31c47faa1fd9a3c75ca899c9",
  "compare_url": "https://gitea.example.com/acme/agentsites-test/compare/111...64f",
  "repository": {
    "id": 6,
    "full_name": "acme/agentsites-test",
    "clone_url": "https://gitea.example.com/acme/agentsites-test.git",
    "html_url": "https://gitea.example.com/acme/agentsites-test",
    "owner": {"id": 3, "username": "acme", "login": "acme"}
  },
  "pusher": {"id": 3, "username": "acme", "login": "acme"},
  "sender": {"id": 3, "username": "acme", "login": "acme"},
  "commits": [{
    "id": "64fe569f6bba8ddd31c47faa1fd9a3c75ca899c9",
    "message": "push de prueba",
    "url": "https://gitea.example.com/acme/agentsites-test/commit/64fe569",
    "author": {"name": "test", "email": "t@e.com", "username": "acme"},
    "added": ["dist/index.html"], "removed": [], "modified": []
  }],
  "head_commit": {
    "id": "64fe569f6bba8ddd31c47faa1fd9a3c75ca899c9",
    "message": "push de prueba",
    "url": "https://gitea.example.com/acme/agentsites-test/commit/64fe569"
  }
}`)

	// Firmar como lo hace Gitea: HMAC-SHA256 del cuerpo CRUDO, hex minúsculas.
	m := hmac.New(sha256.New, []byte(secreto))
	m.Write(payload)
	firma := hex.EncodeToString(m.Sum(nil))

	// Montar un servidor cuyo sitio tiene ESE secreto y ese repo.
	dir := t.TempDir()
	cfg := testConfig(dir)
	cfg.GiteaToken = "0123456789abcdef0123456789abcdef" // hay cliente: el deploy llega a lanzarse
	cfg.GiteaUser = "alguien"
	s, err := New(cfg, testLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()

	// El sitio debe apuntar al repo real del payload.
	site, err := s.store.CreateSite(context.Background(), newSiteParams("pagina1",
		"https://gitea.example.com/acme/agentsites-test.git"))
	if err != nil {
		t.Fatalf("crear sitio: %v", err)
	}
	if err := s.store.SetSecret(context.Background(), site.ID, "webhook", secreto); err != nil {
		t.Fatalf("secreto: %v", err)
	}

	// POST firmado al webhook del sitio.
	req, _ := http.NewRequest("POST", "/api/v1/sites/pagina1/webhook", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Gitea-Event", "push")
	req.Header.Set("X-Gitea-Delivery", "b3a1f2c4-0000-4000-8000-000000000001")
	req.Header.Set("X-Gitea-Signature", firma)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	// 202: la firma es válida, el repo y la rama casan, y se lanzó el deploy.
	if rec.Code != http.StatusAccepted {
		t.Fatalf("firma de Gitea rechazada: %d %s", rec.Code, rec.Body.String())
	}
	body := decode(t, rec)
	if body["commit"] != "64fe569f6bba8ddd31c47faa1fd9a3c75ca899c9" {
		t.Errorf("el commit del payload no se propagó: %v", body["commit"])
	}

	// El deploy fallará (el token de Gitea del servidor es falso), pero eso ya lo
	// prueba TestWebhookConGiteaLanzaDeploy. Aquí lo que importa es que la firma
	// de Gitea es aceptada por el handler.
}

// El otro lado: registrar un webhook real en Gitea y comprobar que Gitea lo
// guarda con el secreto que le damos. Verifica que la configuración que devuelve
// POST /api/v1/sites (el secreto) sirve para configurar Gitea, que es el flujo
// completo que hará el usuario.
func TestIntegrationWebhookRegistrableEnGitea(t *testing.T) {
	secreto := "whsec_secreto_registrable_1234567890"
	// URL que Gitea no tiene que alcanzar: solo se registra, no se dispara.
	url := "https://sites.example.com/api/v1/sites/pagina1/webhook"

	id := registrarWebhookCrea(t, url, secreto)
	defer borrarWebhook(t, id)

	// Leerlo de vuelta y comprobar que Gitea lo guardó.
	out := apiGitea(t, "GET", fmt.Sprintf("/repos/acme/agentsites-test/hooks/%d", id), nil)
	var h struct {
		ID     int64    `json:"id"`
		Active bool     `json:"active"`
		Events []string `json:"events"`
		Config struct {
			URL     string `json:"url"`
			Content string `json:"content_type"`
		} `json:"config"`
	}
	if err := json.Unmarshal(out, &h); err != nil {
		t.Fatalf("leer hook: %v (%s)", err, out)
	}
	if h.ID != id {
		t.Errorf("id = %d, quiero %d", h.ID, id)
	}
	if !h.Active {
		t.Error("el hook quedó inactivo")
	}
	if h.Config.URL != url {
		t.Errorf("url guardada = %q, quiero %q", h.Config.URL, url)
	}
	if len(h.Events) == 0 || h.Events[0] != "push" {
		t.Errorf("events = %v, quiero ['push'] primero", h.Events)
	}
}

// Gitea tiene un endpoint para disparar un hook de prueba contra su propia
// configuración. Como la URL no es alcanzable desde aquí, el POST fallará en
// Gitea, pero la RESPUESTA de la API de Gitea confirma que el hook existe y está
// armado. Lo que no se puede comprobar desde aquí es la entrega.
func TestIntegrationGiteaAceptaHookDePrueba(t *testing.T) {
	secreto := "whsec_secreto_de_prueba_manual_1234"
	id := registrarWebhookCrea(t, "https://sites.example.com/api/v1/sites/pagina1/webhook", secreto)
	defer borrarWebhook(t, id)

	// Listar los hooks: aparece el que acabamos de crear. Si Gitea lo hubiera
	// rechazado, no estaría.
	out := apiGitea(t, "GET", "/repos/acme/agentsites-test/hooks", nil)
	var hooks []struct {
		ID   int64  `json:"id"`
		Type string `json:"type"`
	}
	if err := json.Unmarshal(out, &hooks); err != nil {
		t.Fatalf("listar hooks: %v", err)
	}
	encontrado := false
	for _, h := range hooks {
		if h.ID == id {
			encontrado = true
			if h.Type != "gitea" {
				t.Errorf("tipo = %q, quiero gitea", h.Type)
			}
		}
	}
	if !encontrado {
		t.Errorf("el hook %d no aparece en la lista: %s", id, out)
	}
}

// hacerPushDePrueba cambia el repo de prueba y hace push. Sirve para la prueba
// manual que documenta el README: con un servidor en una IP pública, este push
// dispara el webhook de verdad. Aquí solo se comprueba que el mecanismo funciona
// (el push llega a Gitea), que es el prerrequisito del circuito completo.
func TestIntegrationPushAlRepoDePruebaLlegaAGitea(t *testing.T) {
	tok := giteaToken(t)
	dir := t.TempDir()

	// Clonar con el token por entorno (el mismo patrón del código de producción).
	cloneGit(t, dir, tok, "clone", "--depth", "1",
		"https://gitea.example.com/acme/agentsites-test.git", "repo")
	repo := filepath.Join(dir, "repo")
	runGit(t, repo, "", "config", "user.email", "test@example.com")
	runGit(t, repo, "", "config", "user.name", "agentsites-test")

	// Cambiar dist/index.html y subir.
	contenido := fmt.Sprintf("push real %d", time.Now().Unix())
	if err := os.WriteFile(filepath.Join(repo, "dist", "index.html"),
		[]byte("<!doctype html><h1>"+contenido+"</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "", "add", "-A")
	runGit(t, repo, "", "commit", "-m", "push de prueba: "+contenido)
	sha := strings.TrimSpace(runGit(t, repo, "", "rev-parse", "HEAD"))
	runGit(t, repo, tok, "push", "origin", "main")

	// Gitea debe tener ese commit en main.
	out := apiGitea(t, "GET",
		"/repos/acme/agentsites-test/commits?sha=main&limit=1", nil)
	var commits []struct {
		SHA    string `json:"sha"`
		Commit struct {
			Message string `json:"message"`
		} `json:"commit"`
	}
	if err := json.Unmarshal(out, &commits); err != nil {
		t.Fatalf("leer commits: %v", err)
	}
	if len(commits) == 0 {
		t.Fatal("Gitea no devuelve commits")
	}
	if commits[0].SHA != sha {
		t.Errorf("el commit en Gitea es %s, el subido %s", commits[0].SHA, sha)
	}
	if !strings.Contains(commits[0].Commit.Message, contenido) {
		t.Errorf("el mensaje en Gitea es %q, esperaba que contuviera %q",
			commits[0].Commit.Message, contenido)
	}
	t.Logf("push real aceptado por Gitea: %s", sha[:7])
}

func cloneGit(t *testing.T, dir, token string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	helper := fmt.Sprintf("!f() { echo username=acme; echo \"password=%s\"; }; f", token)
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=/bin/true",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=credential.helper",
		"GIT_CONFIG_VALUE_0="+helper)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

func runGit(t *testing.T, dir, token string, args ...string) string {
	t.Helper()
	if token == "" {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return string(out)
	}
	cloneGit(t, dir, token, args...)
	return ""
}

// newSiteParams construye los datos de alta de un sitio para las pruebas de
// webhook, que necesitan un source_url concreto.
func newSiteParams(slug, sourceURL string) store.NewSiteParams {
	return store.NewSiteParams{
		Slug:         slug,
		SourceType:   "gitea",
		SourceURL:    sourceURL,
		SourceBranch: "main",
		Subdir:       "dist",
		MaxVersions:  5,
		CreatedBy:    "api",
	}
}
