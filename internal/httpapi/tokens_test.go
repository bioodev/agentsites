package httpapi

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func con(s *Server, token, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	return rec
}

func quiero(t *testing.T, rec *httptest.ResponseRecorder, code int) {
	t.Helper()
	if rec.Code != code {
		t.Fatalf("status = %d, quiero %d: %s", rec.Code, code, rec.Body.String())
	}
}

func crearToken(t *testing.T, s *Server, nombre string) string {
	t.Helper()
	rec := do(t, s, "POST", "/api/v1/tokens", map[string]string{"name": nombre})
	quiero(t, rec, http.StatusCreated)
	var out struct{ Name, Token string }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Name != nombre || !strings.HasPrefix(out.Token, "agt_") || len(out.Token) < 40 || strings.Contains(out.Token, "whsec") {
		t.Fatalf("respuesta = %+v", out)
	}
	return out.Token
}

func crearSitio(t *testing.T, s *Server, slug string) string {
	t.Helper()
	rec := do(t, s, "POST", "/api/v1/sites", map[string]string{"slug": slug, "source_type": "upload"})
	quiero(t, rec, http.StatusCreated)
	var out struct {
		Webhook struct{ Secret string }
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Webhook.Secret
}

func TestTokenDeAgenteListaSitios(t *testing.T) {
	s := newTestServerFull(t)
	quiero(t, con(s, crearToken(t, s, "agente"), "GET", "/api/v1/sites", ""), 200)
}

func TestAgenteNoBorraNiRota(t *testing.T) {
	s := newTestServerFull(t)
	crearSitio(t, s, "pagina")
	agente := crearToken(t, s, "agente")
	for _, c := range []struct{ metodo, ruta, cuerpo string }{
		{"DELETE", "/api/v1/sites/pagina", ""},
		{"POST", "/api/v1/sites/pagina/webhook-secret", ""},
		{"POST", "/api/v1/tokens", `{"name":"otro"}`},
		{"GET", "/api/v1/tokens", ""},
		{"DELETE", "/api/v1/tokens/agente", ""},
	} {
		if rec := con(s, agente, c.metodo, c.ruta, c.cuerpo); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s = %d, quiero 403", c.metodo, c.ruta, rec.Code)
		}
	}
}

func TestTokenRevocado401(t *testing.T) {
	s := newTestServerFull(t)
	agente := crearToken(t, s, "agente")
	quiero(t, do(t, s, "DELETE", "/api/v1/tokens/agente", nil), http.StatusNoContent)
	quiero(t, con(s, agente, "GET", "/api/v1/sites", ""), 401)
	quiero(t, do(t, s, "DELETE", "/api/v1/tokens/agente", nil), http.StatusNotFound)
}

func TestListaNoMuestraSecretos(t *testing.T) {
	s := newTestServerFull(t)
	agente := crearToken(t, s, "agente")
	rec := do(t, s, "GET", "/api/v1/tokens", nil)
	quiero(t, rec, 200)
	cuerpo := rec.Body.String()
	sum := sha256.Sum256([]byte(agente))
	if !strings.Contains(cuerpo, `"agente"`) || strings.Contains(cuerpo, agente) ||
		strings.Contains(cuerpo, hex.EncodeToString(sum[:])) || strings.Contains(cuerpo, "hash") {
		t.Fatalf("lista = %s", cuerpo)
	}
}

func TestCrearTokenNombreInvalido400(t *testing.T) {
	s := newTestServerFull(t)
	for _, body := range []string{`{"name":""}`, `{"name":"con espacio"}`, `{"name":"` + strings.Repeat("a", 41) + `"}`, `no es json`} {
		if rec := con(s, testToken, "POST", "/api/v1/tokens", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%q = %d, quiero 400", body, rec.Code)
		}
	}
	crearToken(t, s, "agente")
	quiero(t, con(s, testToken, "POST", "/api/v1/tokens", `{"name":"agente"}`), http.StatusConflict)
}

func TestRotarSecreto(t *testing.T) {
	s := newTestServerFull(t)
	viejo := crearSitio(t, s, "pagina")
	rec := do(t, s, "POST", "/api/v1/sites/pagina/webhook-secret", nil)
	quiero(t, rec, 200)
	var out struct {
		Webhook struct{ Secret string }
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	firmar := func(secreto string) *httptest.ResponseRecorder {
		cuerpo := `{"ref":"refs/heads/main","after":"abc123","repository":{"full_name":"a/b"}}`
		m := hmac.New(sha256.New, []byte(secreto))
		m.Write([]byte(cuerpo))
		r := httptest.NewRequest("POST", "/api/v1/sites/pagina/webhook", strings.NewReader(cuerpo))
		r.Header.Set("X-Gitea-Signature", hex.EncodeToString(m.Sum(nil)))
		r.Header.Set("X-Gitea-Event", "push")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	quiero(t, firmar(viejo), 401)
	quiero(t, firmar(out.Webhook.Secret), 200)
}

func TestRotarSitioInexistente404(t *testing.T) {
	s := newTestServerFull(t)
	quiero(t, do(t, s, "POST", "/api/v1/sites/no-existe/webhook-secret", nil), 404)
}
