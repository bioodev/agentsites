package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const goodToken = "0123456789abcdef0123456789abcdef"

// newProtected monta un mux con una ruta protegida y devuelve el handler final.
func newProtected(t *testing.T, token string) http.Handler {
	t.Helper()
	inner := http.NewServeMux()
	inner.HandleFunc("GET /api/v1/sites", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("protegido"))
	})
	inner.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	})
	inner.HandleFunc("POST /api/v1/sites/pagina1/webhook", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("webhook"))
	})
	return Bearer(token, inner)
}

func req(t *testing.T, h http.Handler, method, path, authHeader string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, nil)
	if authHeader != "" {
		r.Header.Set("Authorization", authHeader)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func TestBearerAllowsCorrectToken(t *testing.T) {
	h := newProtected(t, goodToken)
	rec := req(t, h, "GET", "/api/v1/sites", "Bearer "+goodToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, quiero 200", rec.Code)
	}
	if rec.Body.String() != "protegido" {
		t.Errorf("cuerpo = %q", rec.Body.String())
	}
}

func TestBearerRejectsMissingHeader(t *testing.T) {
	h := newProtected(t, goodToken)
	rec := req(t, h, "GET", "/api/v1/sites", "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, quiero 401", rec.Code)
	}
	// Sin WWW-Authenticate el cliente no sabe que debe autenticarse.
	if got := rec.Header().Get("WWW-Authenticate"); !strings.HasPrefix(got, "Bearer") {
		t.Errorf("WWW-Authenticate = %q, debe empezar por Bearer", got)
	}
}

func TestBearerRejectsWrongToken(t *testing.T) {
	h := newProtected(t, goodToken)
	rec := req(t, h, "GET", "/api/v1/sites", "Bearer 99999999999999999999999999999999")
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, quiero 401", rec.Code)
	}
}

func TestBearerRejectsPrefixOfRealToken(t *testing.T) {
	// Un token que es prefijo del bueno debe fallar: comparar con strings.HasPrefix
	// o con == sobre un prefijo sería un agujero.
	h := newProtected(t, goodToken)
	rec := req(t, h, "GET", "/api/v1/sites", "Bearer "+goodToken[:20])
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, quiero 401 con un prefijo del token", rec.Code)
	}
}

func TestBearerRejectsMalformedHeaders(t *testing.T) {
	h := newProtected(t, goodToken)
	casos := []struct {
		nombre string
		header string
	}{
		{"solo el esquema", "Bearer"},
		{"Bearer sin token", "Bearer "},
		{"Basic en vez de Bearer", "Basic " + goodToken},
		{"token sin esquema", goodToken},
		{"esquema sucio", "BearerX" + goodToken},
		{"espacios de más", "Bearer   " + goodToken},
		{"coma", "Bearer," + goodToken},
		{"punto y coma", "Bearer;" + goodToken},
	}
	for _, c := range casos {
		rec := req(t, h, "GET", "/api/v1/sites", c.header)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, quiero 401 (header %q)", c.nombre, rec.Code, c.header)
		}
	}
}

func TestBearerSchemeIsCaseInsensitive(t *testing.T) {
	// RFC 7235: el esquema de autenticación no distingue mayúsculas.
	h := newProtected(t, goodToken)
	for _, esquema := range []string{"Bearer", "bearer", "BEARER", "BeArEr"} {
		rec := req(t, h, "GET", "/api/v1/sites", esquema+" "+goodToken)
		if rec.Code != http.StatusOK {
			t.Errorf("esquema %q: status = %d, quero 200", esquema, rec.Code)
		}
	}
}

func TestBearerTrimsSurroundingWhitespace(t *testing.T) {
	h := newProtected(t, goodToken)
	rec := req(t, h, "GET", "/api/v1/sites", "Bearer \t"+goodToken+"\t")
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, quiero 200 (espacios alrededor del token)", rec.Code)
	}
}

func TestBearerLeavesPublicPathsOpen(t *testing.T) {
	h := newProtected(t, goodToken)
	for _, ruta := range []string{"/healthz", "/", "/api/v1/sites/pagina1/webhook"} {
		rec := req(t, h, "GET", ruta, "")
		if rec.Code == http.StatusUnauthorized {
			t.Errorf("%s no debe pedir token: /healthz lo consulta el orquestador, / "+
				"es la raíz de diagnóstico y el webhook tiene HMAC propio", ruta)
		}
	}
}

// El fallo que este middleware casi tuvo: usar "/" como prefijo público abriría
// TODA la API. Estos son los paths que se colarían con ese error.
func TestRootIsNotAPrefix(t *testing.T) {
	h := newProtected(t, goodToken)
	protegidos := []string{
		"/api/v1/sites",
		"/api/v1/sites/pagina1",
		"/api/v1/sites/pagina1/deploy",
		"/api/v1/deployments/42",
		"/healthcheck", // empieza como /healthz pero es otro endpoint
		"/healthzz",
		"/api/v1/sites/pagina1/webhooks", // empieza como webhook pero es otro
		"/api/v1/sites/webhook",
		"/admin",
		"/debug/pprof",
	}
	for _, ruta := range protegidos {
		rec := req(t, h, "GET", ruta, "")
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s devolvió %d, debe exigir token: solo /healthz, / y "+
				"los .../webhook están abiertos", ruta, rec.Code)
		}
	}
	// Casos que aparecieron al tabular la lógica del sufijo: el prefijo y el
	// sufijo se solapan, y con aritmética de índices eso daba un panic.
	for _, ruta := range []string{"/api/v1/sites//webhook"} {
		rec := req(t, h, "GET", ruta, "")
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s devolvió %d, debe exigir token", ruta, rec.Code)
		}
	}
	// "/api/v1/sites/webhook/webhook" SÍ está abierto, y está bien: "webhook" es un
	// slug válido, y si algún día existe un sitio con ese nombre, su webhook vive
	// ahí. El sufijo repetido no es un agujero, es un caso legítimo.
	rec := req(t, h, "POST", "/api/v1/sites/webhook/webhook", "")
	if rec.Code == http.StatusUnauthorized {
		t.Error("…/sites/webhook/webhook debe quedar abierto: el slug 'webhook' es válido")
	}
}

// Un slug de sitio no puede contener barras, así que "…/webhook" solo es alcanzable
// con un slug legítimo. Aun así, el sufijo debe exigir HMAC: que el middleware lo
// deje pasar no significa que el handler lo acepte.
func TestWebhookPathIsOpenButWebhookHandlerStillVerifies(t *testing.T) {
	// Este test documenta la frontera: el middleware abre el path, la
	// autenticación del webhook es responsabilidad de gitea/webhook.go (Task 7).
	// Aquí se comprueba solo que el middleware no lo bloquea prematuramente.
	h := newProtected(t, goodToken)
	rec := req(t, h, "POST", "/api/v1/sites/pagina1/webhook", "")
	if rec.Code == http.StatusUnauthorized {
		t.Error("el path del webhook no debe exigir Bearer: usa HMAC del cuerpo")
	}
}

func TestBearerRejectsEmptyConfiguredToken(t *testing.T) {
	// Si el token configurado está vacío, *todo* pasa si no se maneja: el servicio
	// quedaría abierto. El middleware tiene que negarse a operar así.
	inner := http.NewServeMux()
	inner.HandleFunc("GET /api/v1/sites", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("protegido"))
	})
	rec := httptest.NewRecorder()
	Bearer("", inner).ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/sites", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("con token vacío, status = %d: debe ser 401, no 200", rec.Code)
	}
}

func TestBearerErrorResponseIsJSON(t *testing.T) {
	h := newProtected(t, goodToken)
	rec := req(t, h, "GET", "/api/v1/sites", "")
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, la API habla JSON también en los errores", ct)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"code"`) || !strings.Contains(body, "unauthorized") {
		t.Errorf("cuerpo = %q, quiere la forma de error de la API", body)
	}
}

// El token no debe aparecer en el cuerpo de la respuesta: los 401 se loguean.
func TestTokenNeverEchoedInResponse(t *testing.T) {
	token := "token-que-no-debe-aparecer-jamas-1234"
	inner := http.NewServeMux()
	inner.HandleFunc("GET /api/v1/sites", func(w http.ResponseWriter, r *http.Request) {})
	rec := httptest.NewRecorder()
	Bearer(token, inner).ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/sites", nil))
	if strings.Contains(rec.Body.String(), token) {
		t.Fatalf("el token se filtró en la respuesta: %s", rec.Body.String())
	}
	if strings.Contains(rec.Header().Get("WWW-Authenticate"), token) {
		t.Fatalf("el token se filtró en WWW-Authenticate")
	}
}

// Comparar tokens con == filtra información por tiempo. La forma barata de evitarlo
// es comparar el hash: ambos operandos miden 32 bytes y el XOR final no depende de
// dónde difieren. Este test no mide tiempos (sería frágil), comprueba que tokens de
// distinta longitud se rechazan igual, que es el síntoma observable.
func TestDifferentLengthTokensRejectedIdentically(t *testing.T) {
	h := newProtected(t, goodToken)
	corto := req(t, h, "GET", "/api/v1/sites", "Bearer x")
	largo := req(t, h, "GET", "/api/v1/sites", "Bearer "+strings.Repeat("x", 500))
	if corto.Code != largo.Code {
		t.Errorf("tokens de distinta longitud dan distinto status (%d vs %d)", corto.Code, largo.Code)
	}
	if corto.Body.String() != largo.Body.String() {
		t.Errorf("cuerpos distintos:\n corto: %s\n largo: %s", corto.Body.String(), largo.Body.String())
	}
}

// Un path con %2F decodificado (r.URL.Path) parece un webhook y se abriría, pero
// ServeMux enruta con la ruta escapada: sin token llegaría a GET /api/v1/sites/{slug}.
func TestBarraEscapadaNoAbreLaAPI(t *testing.T) {
	h := newProtected(t, goodToken)
	protegidos := []struct{ metodo, ruta string }{
		{"GET", "/api/v1/sites/x%2Fwebhook"},
		{"DELETE", "/api/v1/sites/x%2Fwebhook"},
		{"GET", "/docs%2Fstatic%2Fx.js"},
	}
	for _, c := range protegidos {
		rec := req(t, h, c.metodo, c.ruta, "")
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s sin token devolvió %d, debe ser 401", c.metodo, c.ruta, rec.Code)
		}
	}
	// El webhook real, sin escapar, sigue abierto y llega a su handler.
	rec := req(t, h, "POST", "/api/v1/sites/pagina1/webhook", "")
	if rec.Code == http.StatusUnauthorized {
		t.Error("POST /api/v1/sites/pagina1/webhook no debe pedir Bearer")
	}
}
