package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Pruebas adversarias de roles sobre el router completo.

// rutasDeAdmin son las operaciones que un agente no puede alcanzar.
var rutasDeAdmin = []struct{ metodo, ruta string }{
	{"DELETE", "/api/v1/sites/pagina"},
	{"DELETE", "/api/v1/sites/pagin%61"},
	{"DELETE", "/api/v1/sites/pagina/"},
	{"DELETE", "//api/v1/sites/pagina"},
	{"DELETE", "/api/v1/sites/x/../pagina"},
	{"DELETE", "/api/v1/sites/pagina%2F"},
	{"POST", "/api/v1/sites/pagina/webhook-secret"},
	{"POST", "/api/v1/sites/pagina/webhook%2Dsecret"},
	{"POST", "/api/v1/tokens"},
	{"POST", "/api/v1/tokens/"},
	{"GET", "/api/v1/tokens"},
	{"HEAD", "/api/v1/tokens"},
	{"GET", "/api/v1/%74okens"},
	{"DELETE", "/api/v1/tokens/agente"},
	{"DELETE", "/api/v1/tokens/webhook"},
}

// Ninguna variante de ruta ni de método deja a un agente completar una operación
// de administrador. Se mira el efecto, no solo el código.
func TestAdversarioAgenteNoAlcanzaAdmin(t *testing.T) {
	s := newTestServerFull(t)
	crearSitio(t, s, "pagina")
	agente := crearToken(t, s, "agente")
	for _, c := range rutasDeAdmin {
		for _, override := range []string{"", "DELETE"} {
			r := httptest.NewRequest(c.metodo, c.ruta, strings.NewReader(`{"name":"colado"}`))
			r.Header.Set("Authorization", "Bearer "+agente)
			r.Header.Set("X-HTTP-Method-Override", override)
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, r)
			if rec.Code >= 200 && rec.Code < 300 {
				t.Errorf("%s %s = %d para un agente: %s", c.metodo, c.ruta, rec.Code, rec.Body)
			}
		}
	}
	quiero(t, do(t, s, "GET", "/api/v1/sites/pagina", nil), 200)
	lista := do(t, s, "GET", "/api/v1/tokens", nil).Body.String()
	if strings.Contains(lista, "colado") || strings.Count(lista, `"revoked_at":null`) != 1 {
		t.Errorf("los tokens cambiaron: %s", lista)
	}
}

func TestAdversarioSinTokenNadaDeLaAPI(t *testing.T) {
	s := newTestServerFull(t)
	for _, m := range []string{"GET", "HEAD", "OPTIONS", "POST", "PUT", "PATCH", "DELETE", "TRACE", "CONNECT"} {
		for _, p := range []string{"/api/v1/sites", "/api/v1/sites/x", "/api/v1/tokens", "/api/v1/deployments/1/logs"} {
			if rec := doRaw(s, m, p); rec.Code >= 200 && rec.Code < 300 {
				t.Errorf("%s %s sin token = %d", m, p, rec.Code)
			}
		}
	}
}

// Revocación mientras el token se usa en paralelo: en cuanto el DELETE responde,
// ninguna petición nueva entra.
func TestAdversarioRevocacionConcurrente(t *testing.T) {
	s := newTestServerFull(t)
	agente := crearToken(t, s, "agente")
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			con(s, agente, "GET", "/api/v1/sites", "")
		}()
	}
	quiero(t, do(t, s, "DELETE", "/api/v1/tokens/agente", nil), http.StatusNoContent)
	// 401, o 429 si las goroutines ya agotaron el límite: lo que no puede es entrar.
	if c := con(s, agente, "GET", "/api/v1/sites", "").Code; c != 401 && c != 429 {
		t.Errorf("token revocado = %d", c)
	}
	wg.Wait()
	// Reusar el nombre no resucita el token viejo.
	crearToken(t, s, "agente")
	if c := con(s, agente, "GET", "/api/v1/sites", "").Code; c == 200 {
		t.Error("el token viejo volvió a valer al reusar el nombre")
	}
}

// Riesgo residual: el agente recibe el secreto de webhook de los sitios que crea
// y revocar su token no lo invalida.
func TestAdversarioRiesgoSecretoSobreviveARevocacion(t *testing.T) {
	s := newTestServerFull(t)
	agente := crearToken(t, s, "agente")
	rec := con(s, agente, "POST", "/api/v1/sites", `{"slug":"del-agente","source_type":"upload"}`)
	quiero(t, rec, http.StatusCreated)
	var out struct{ Webhook struct{ Secret string } }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	quiero(t, do(t, s, "DELETE", "/api/v1/tokens/agente", nil), http.StatusNoContent)
	r := httptest.NewRequest("POST", "/api/v1/sites/del-agente/webhook", strings.NewReader("{}"))
	r.Header.Set("X-Gitea-Signature", firmaDe(out.Webhook.Secret, "{}"))
	r.Header.Set("X-Gitea-Event", "ping")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	t.Logf("webhook firmado tras revocar el token: %d (rotar el secreto a mano)", w.Code)
}
