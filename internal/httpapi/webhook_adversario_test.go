package httpapi

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Pruebas adversarias del webhook: firma y carrera con la rotación del secreto.

func firmaDe(secreto, cuerpo string) string {
	m := hmac.New(sha256.New, []byte(secreto))
	m.Write([]byte(cuerpo))
	return hex.EncodeToString(m.Sum(nil))
}

func webhookCon(s *Server, slug, firma, cuerpo string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/v1/sites/"+slug+"/webhook", strings.NewReader(cuerpo))
	r.Header.Set("X-Gitea-Signature", firma)
	r.Header.Set("X-Gitea-Event", "ping")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	return rec
}

func TestAdversarioWebhookFirmasMalformadas(t *testing.T) {
	s := newTestServerFull(t)
	sec := crearSitio(t, s, "pagina")
	buena := firmaDe(sec, "{}")
	for _, f := range []string{
		"", "0", "zz", buena[:62], buena + "00", "sha256=" + buena, firmaDe("", "{}"),
		firmaDe(sec, "{} "), firmaDe(testToken, "{}"),
	} {
		if rec := webhookCon(s, "pagina", f, "{}"); rec.Code != http.StatusUnauthorized {
			t.Errorf("firma %q = %d, quiero 401", f, rec.Code)
		}
	}
	// La firma de un sitio no vale para otro.
	crearSitio(t, s, "otra")
	quiero(t, webhookCon(s, "otra", buena, "{}"), http.StatusUnauthorized)
	quiero(t, webhookCon(s, "pagina", buena, "{}"), http.StatusOK)
}

// Sin autenticación, la respuesta distingue un sitio que existe de uno que no:
// sirve para enumerar slugs, y aquí no actúa el límite de intentos.
func TestAdversarioWebhookNoRevelaSitios(t *testing.T) {
	s := newTestServerFull(t)
	crearSitio(t, s, "privado-x7k2")
	existe := webhookCon(s, "privado-x7k2", "00", "{}")
	falta := webhookCon(s, "no-existe", "00", "{}")
	if existe.Code != falta.Code {
		t.Errorf("existente = %d, inexistente = %d: permite enumerar sitios", existe.Code, falta.Code)
	}
}

// Rotaciones y webhooks a la vez: al final solo vale el último secreto guardado.
func TestAdversarioRotacionConcurrente(t *testing.T) {
	s := newTestServerFull(t)
	viejo := crearSitio(t, s, "pagina")
	var mu sync.Mutex
	var nuevos []string
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			rec := do(t, s, "POST", "/api/v1/sites/pagina/webhook-secret", nil)
			var out struct{ Webhook struct{ Secret string } }
			if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
				t.Errorf("rotar = %d: %s", rec.Code, rec.Body)
				return
			}
			mu.Lock()
			nuevos = append(nuevos, out.Webhook.Secret)
			mu.Unlock()
		}()
		go func() {
			defer wg.Done()
			if c := webhookCon(s, "pagina", firmaDe(viejo, "{}"), "{}").Code; c != 200 && c != 401 {
				t.Errorf("webhook durante la rotación = %d", c)
			}
		}()
	}
	wg.Wait()
	quiero(t, webhookCon(s, "pagina", firmaDe(viejo, "{}"), "{}"), http.StatusUnauthorized)
	validos := 0
	for _, sec := range nuevos {
		if webhookCon(s, "pagina", firmaDe(sec, "{}"), "{}").Code == 200 {
			validos++
		}
	}
	if validos != 1 {
		t.Errorf("secretos válidos tras rotar = %d, quiero 1", validos)
	}
}

func TestAdversarioWebhookCuerpoEnorme(t *testing.T) {
	s := newTestServerFull(t)
	sec := crearSitio(t, s, "pagina")
	cuerpo := strings.Repeat("a", int(s.cfg.WebhookMaxBody)+1)
	quiero(t, webhookCon(s, "pagina", firmaDe(sec, cuerpo), cuerpo), http.StatusBadRequest)
}
