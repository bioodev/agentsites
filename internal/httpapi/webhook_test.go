package httpapi

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"agentsites/internal/store"
)

// payload de push de Gitea, reducido a lo que el handler lee.
const pushPayload = `{
  "ref": "refs/heads/main",
  "before": "1111111111111111111111111111111111111111",
  "after": "64fe569f6bba8ddd31c47faa1fd9a3c75ca899c9",
  "repository": {
    "full_name": "owner/repo",
    "clone_url": "https://gitea.example.com/owner/repo.git",
    "html_url": "https://gitea.example.com/owner/repo"
  },
  "sender": {"username": "alguien"},
  "commits": [{"id":"64fe569","message":"cambio","url":"https://x/1"}],
  "head_commit": {"id":"64fe569","message":"cambio","url":"https://x/1"}
}`

// conPayload reemplaza el repositorio y la rama del payload.
func conPayload(ref, repo, commit string) string {
	p := strings.NewReplacer(
		`"refs/heads/main"`, `"`+ref+`"`,
		`"owner/repo"`, `"`+repo+`"`,
		`"64fe569f6bba8ddd31c47faa1fd9a3c75ca899c9"`, `"`+commit+`"`,
		`"64fe569"`, `"`+commit[:7]+`"`,
	).Replace(pushPayload)
	return p
}

// hook firma un payload y hace la request al webhook del sitio.
func hook(t *testing.T, s *Server, secret, evento, body string) *httptest.ResponseRecorder {
	t.Helper()
	path := "/api/v1/sites/pagina1/webhook"
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest("POST", path, nil)
	} else {
		req = httptest.NewRequest("POST", path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-Gitea-Event", evento)
	if secret != "" && body != "" {
		m := hmac.New(sha256.New, []byte(secret))
		m.Write([]byte(body))
		req.Header.Set("X-Gitea-Signature", hex.EncodeToString(m.Sum(nil)))
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

// nuevoSitioConSecreto crea un sitio y guarda su secreto de webhook.
func nuevoSitioConSecreto(t *testing.T, s *Server, secret string) {
	t.Helper()
	site, err := s.store.CreateSite(t.Context(), store.NewSiteParams{
		Slug:         "pagina1",
		SourceType:   "gitea",
		SourceURL:    "https://gitea.example.com/owner/repo.git",
		SourceBranch: "main",
		Subdir:       "dist",
		MaxVersions:  5,
		CreatedBy:    "api",
	})
	if err != nil {
		t.Fatalf("crear sitio: %v", err)
	}
	if err := s.store.SetSecret(t.Context(), site.ID, "webhook", secret); err != nil {
		t.Fatalf("guardar secreto: %v", err)
	}
}

const sec = "whsec_secreto_de_prueba_largo"

func TestWebhookFirmaValidaAceptada(t *testing.T) {
	s := newTestServerFull(t)
	nuevoSitioConSecreto(t, s, sec)
	// Sin cliente de Gitea el deploy no puede arrancar. Lo importante es que la
	// firma se ACEPTE (no 401) y que el error diga la verdad: 503 no_gitea.
	rec := hook(t, s, sec, "push", pushPayload)
	if rec.Code == http.StatusUnauthorized {
		t.Errorf("firma válida pero rechazada: %d %s", rec.Code, rec.Body.String())
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("status = %d, quiero 503 (sin cliente de Gitea): %s", rec.Code, rec.Body.String())
	}
	if code := decode(t, rec)["error"].(map[string]any)["code"]; code != "no_gitea" {
		t.Errorf("error.code = %v, quiero no_gitea", code)
	}
}

func TestWebhookFirmaInvalidaRechazada(t *testing.T) {
	s := newTestServerFull(t)
	nuevoSitioConSecreto(t, s, sec)
	rec := hook(t, s, "otro-secreto-del-todo", "push", pushPayload)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("firma inválida = %d, quiero 401: %s", rec.Code, rec.Body.String())
	}
	if code := decode(t, rec)["error"].(map[string]any)["code"]; code != "bad_signature" {
		t.Errorf("error.code = %v, quiero bad_signature", code)
	}
}

func TestWebhookSinFirmaRechazada(t *testing.T) {
	s := newTestServerFull(t)
	nuevoSitioConSecreto(t, s, sec)
	// Con secreto="" el helper no pone la cabecera.
	rec := hook(t, s, "", "push", pushPayload)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("sin firma = %d, quiero 401", rec.Code)
	}
}

// La firma se calcula sobre los bytes CRUDOS. Si el handler re-marshaleara el
// JSON antes de verificar, el orden de las claves cambiaría y la firma no
// casaría. Este test manda un JSON con espacios y claves en un orden "raro" que
// solo es válido si se verifica sobre el cuerpo literal.
func TestWebhookFirmaSobreBytesCrudos(t *testing.T) {
	s := newTestServerFull(t)
	nuevoSitioConSecreto(t, s, sec)

	// JSON con formato unusual: espacios, saltos de línea, orden invertido.
	raro := `{
		"after":  "64fe569f6bba8ddd31c47faa1fd9a3c75ca899c9",
		"ref":    "refs/heads/main",
		"repository":   {   "full_name":"owner/repo"   },
		"commits": []
	}`
	rec := hook(t, s, sec, "push", raro)
	if rec.Code == http.StatusUnauthorized {
		t.Errorf("un JSON con formato unusual pero firma correcta fue rechazado: %s", rec.Body.String())
	}
}

// Un sitio sin secreto: 401, no 200. Si se aceptara, cualquiera queanzer el
// endpoint desplegaría el sitio.
func TestWebhookSitioSinSecretoRechazado(t *testing.T) {
	s := newTestServerFull(t)
	// Crear el sitio SIN secreto.
	s.store.CreateSite(t.Context(), store.NewSiteParams{
		Slug: "pagina1", SourceType: "gitea",
		SourceURL:    "https://gitea.example.com/owner/repo.git",
		SourceBranch: "main", Subdir: "dist", MaxVersions: 5, CreatedBy: "api",
	})
	rec := hook(t, s, sec, "push", pushPayload)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("sitio sin secreto = %d, quiero 401: %s", rec.Code, rec.Body.String())
	}
	if code := decode(t, rec)["error"].(map[string]any)["code"]; code != "bad_signature" {
		t.Errorf("error.code = %v, quiero bad_signature (igual que cualquier rechazo)", code)
	}
}

func TestWebhookEventoNoPushSeIgnora(t *testing.T) {
	s := newTestServerFull(t)
	nuevoSitioConSecreto(t, s, sec)
	// Un hook en "all events" manda issues, stars, forks... Todos 200, o Gitea
	// marcaría el hook como fallido y lo desactivaría.
	for _, ev := range []string{"issues", "star", "release", "create", "delete", "fork", "pull_request", ""} {
		rec := hook(t, s, sec, ev, pushPayload)
		if rec.Code != http.StatusOK {
			t.Errorf("evento %q = %d, quiero 200 ignorado", ev, rec.Code)
		}
	}
}

// Push de otro repo: 200 ignorado. El secreto es el del sitio, pero el push es de
// un repo distinto: no debe desplegar.
func TestWebhookPushDeOtroRepoIgnorado(t *testing.T) {
	s := newTestServerFull(t)
	nuevoSitioConSecreto(t, s, sec)
	otro := conPayload("refs/heads/main", "otro/repo", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	rec := hook(t, s, sec, "push", otro)
	if rec.Code != http.StatusOK {
		t.Errorf("push de otro repo = %d, quiero 200 ignorado: %s", rec.Code, rec.Body.String())
	}
	if h := rec.Header().Get("X-AgentSites-Ignored"); h == "" {
		t.Error("debería explicar en una cabecera por qué se ignoró")
	}
}

func TestWebhookPushAOtraRamaIgnorado(t *testing.T) {
	s := newTestServerFull(t)
	nuevoSitioConSecreto(t, s, sec)
	otra := conPayload("refs/heads/develop", "owner/repo", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	rec := hook(t, s, sec, "push", otra)
	if rec.Code != http.StatusOK {
		t.Errorf("push a otra rama = %d, quiero 200", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("X-AgentSites-Ignored"), "rama") {
		t.Errorf("la cabecera debería mencionar la rama: %q", rec.Header().Get("X-AgentSites-Ignored"))
	}
}

func TestWebhookPushDeTagIgnorado(t *testing.T) {
	s := newTestServerFull(t)
	nuevoSitioConSecreto(t, s, sec)
	tag := conPayload("refs/tags/v1.0.0", "owner/repo", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	rec := hook(t, s, sec, "push", tag)
	if rec.Code != http.StatusOK {
		t.Errorf("push de tag = %d, quiero 200 ignorado", rec.Code)
	}
}

func TestWebhookRamaBorradaIgnorada(t *testing.T) {
	s := newTestServerFull(t)
	nuevoSitioConSecreto(t, s, sec)
	borrada := conPayload("refs/heads/main", "owner/repo", "0000000000000000000000000000000000000000")
	rec := hook(t, s, sec, "push", borrada)
	if rec.Code != http.StatusOK {
		t.Errorf("borrado de rama = %d, quiero 200 ignorado", rec.Code)
	}
}

func TestWebhookPayloadInvalidoRechazado(t *testing.T) {
	s := newTestServerFull(t)
	nuevoSitioConSecreto(t, s, sec)
	// Con firma pero cuerpo que no es un push válido: 400.
	for _, body := range []string{`{roto`, `null`, `[]`} {
		rec := hook(t, s, sec, "push", body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("cuerpo %q = %d, quiero 400", body, rec.Code)
		}
	}
	// Cuerpo vacío: no hay firma que verificar, así que 401 es lo correcto. El
	// orden importa: la firma se comprueba ANTES de mirar el cuerpo, y sin
	// secreto del solicitante no hay nada que validar.
	rec := hook(t, s, sec, "push", "")
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("cuerpo vacío sin firma = %d, quiero 401", rec.Code)
	}
}

func TestWebhookDeSitioInexistente(t *testing.T) {
	s := newTestServerFull(t)
	// Un sitio que no existe responde igual que una firma mala: no se puede enumerar.
	req := httptest.NewRequest("POST", "/api/v1/sites/noexiste/webhook", strings.NewReader(pushPayload))
	req.Header.Set("X-Gitea-Event", "push")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, quiero 401", rec.Code)
	}
}

// La defensa contra replay: el mismo 'after' dos veces. El segundo debe ignorarse
// aunque la firma sea válida.
func TestWebhookReplayDelMismoCommitSeIgnora(t *testing.T) {
	s := newTestServerFull(t)
	nuevoSitioConSecreto(t, s, sec)

	// Simular un deploy previo exitoso con ese commit.
	dep, err := s.store.StartDeployment(t.Context(), store.StartParams{
		SiteID: 1, Slug: "pagina1", Trigger: "api",
	})
	if err != nil {
		t.Fatal(err)
	}
	sha := "64fe569f6bba8ddd31c47faa1fd9a3c75ca899c9"
	v := 1
	s.store.FinishDeployment(t.Context(), store.FinishParams{
		DeploymentID: dep.ID, Status: "success", Version: &v, CommitSHA: &sha,
	})

	rec := hook(t, s, sec, "push", pushPayload)
	if rec.Code != http.StatusOK {
		t.Errorf("replay del mismo commit = %d, quiero 200 ignorado: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("X-AgentSites-Ignored"), "ya era") {
		t.Errorf("la cabecera debería explicar el replay: %q", rec.Header().Get("X-AgentSites-Ignored"))
	}
}

// Un cuerpo enorme no debe tumbar el servicio, aunque la firma no cuadre.
func TestWebhookCuerpoGiganteRechazado(t *testing.T) {
	s := newTestServerFull(t)
	nuevoSitioConSecreto(t, s, sec)
	// 10 MB, por encima del límite de 2 MB.
	grande := `{"pad":"` + strings.Repeat("A", 10*1024*1024) + `"}`
	rec := hook(t, s, sec, "push", grande)
	if rec.Code != http.StatusBadRequest && rec.Code != http.StatusUnauthorized {
		t.Errorf("cuerpo de 10 MB = %d, quiero 400 o 401", rec.Code)
	}
}

// La cabecera X-AgentSites-Ignored va con lo que Gitea pone en la razón; no puede
// llevar CR ni LF porque romperían la respuesta HTTP.
func TestSanitizarHeader(t *testing.T) {
	casos := []struct{ in, noTiene string }{
		{"texto normal", "normal"},
		{"con\r\nCRLF", "CRLF"},
		{"con\nsalto", "salto"},
		{"con\x00nulo", "nulo"},
		{strings.Repeat("x", 500), strings.Repeat("x", 500)},
	}
	for _, c := range casos {
		got := sanitizarHeader(c.in)
		if strings.ContainsAny(got, "\r\n\x00") {
			t.Errorf("sanitizarHeader(%q) = %q: quedan caracteres de control", c.in, got)
		}
		if len(got) > 120 {
			t.Errorf("sanitizarHeader(%q) = %d chars, no debe pasar de 120", c.in, len(got))
		}
	}
}

// El webhook no pide token: es la excepción documentada en internal/auth.
func TestWebhookNoExigeBearer(t *testing.T) {
	s := newTestServerFull(t)
	nuevoSitioConSecreto(t, s, sec)
	// hook() no pone Authorization: Bearer. Si el middleware lo exigiera, sería 401
	// por auth, no por firma. Con firma válida tiene que pasar de largo.
	rec := hook(t, s, sec, "push", pushPayload)
	if code := decode(t, rec)["error"]; code != nil {
		if code.(map[string]any)["code"] == "unauthorized" {
			t.Error("el webhook está exigiendo el Bearer token: usa HMAC, no el token")
		}
	}
}

func TestWebhookConGiteaLanzaDeploy(t *testing.T) {
	// Con un token de Gitea (aunque inválido) el handler llega a lanzar el deploy,
	// que fallará después al clonar, pero el 202 tiene que haber salido.
	dir := t.TempDir()
	cfg := testConfig(dir)
	cfg.GiteaToken = "0123456789abcdef0123456789abcdef"
	cfg.GiteaUser = "alguien"
	s, err := New(cfg, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	nuevoSitioConSecreto(t, s, sec)

	// El commit 'after' es nuevo (no hay deploy previo), así que debe lanzar.
	rec := hook(t, s, sec, "push", pushPayload)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, quiero 202: %s", rec.Code, rec.Body.String())
	}
	body := decode(t, rec)
	if body["deployment_id"] == nil {
		t.Error("la respuesta debe traer deployment_id")
	}
	if loc := rec.Header().Get("Location"); loc == "" {
		t.Error("el 202 debe traer Location")
	}

	// El deploy fallará (token inválido) pero no debe dejar el sitio publicado.
	id := int64(body["deployment_id"].(float64))
	deadline := time.Now().Add(40 * time.Second)
	for time.Now().Before(deadline) {
		d, err := s.store.GetDeployment(t.Context(), id)
		if err == nil && d.Status != "running" {
			if d.Status != "failed" {
				t.Errorf("con un token inválido el deploy debería fallar, terminó en %q", d.Status)
			}
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
}
