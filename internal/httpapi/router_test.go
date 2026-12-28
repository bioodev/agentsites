package httpapi

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"agentsites/internal/config"
)

const testToken = "0123456789abcdef0123456789abcdef"

func newTestServer(t *testing.T) *Server {
	t.Helper()
	cfg := &config.Config{
		Addr:           ":8080",
		BaseURL:        "https://sites.example.com",
		SitesDir:       "/srv/sites",
		DBPath:         filepath.Join(t.TempDir(), "agentsites.db"),
		APIToken:       testToken,
		DocsEnabled:    true,
		MaxUploadBytes: 512 << 20,
		MaxSiteBytes:   2048 << 20,
		MaxFileBytes:   20 << 20,
		WebhookMaxBody: 2 << 20,
	}
	s, err := New(cfg, slog.New(slog.NewTextHandler(&strings.Builder{}, nil)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestNewRejectsNilConfig(t *testing.T) {
	if _, err := New(nil, nil); err == nil {
		t.Fatal("New con config nil debe fallar: arrancar con la config a medias es peor que no arrancar")
	}
}

func TestHealthzNeedsNoAuth(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest("GET", "/healthz", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, quiero 200 (healthz no lleva autenticación)", rec.Code)
	}
	// Con charset: el JSON lleva acentos, y sin declararlo algunos clientes
	// lo malinterpretan.
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, quiero application/json", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, un healthcheck cacheado miente", cc)
	}
	if !strings.Contains(rec.Body.String(), `"status":"ok"`) {
		t.Errorf("cuerpo = %q, quiero status ok", rec.Body.String())
	}
}

func TestHealthzRejectsOtherMethods(t *testing.T) {
	s := newTestServer(t)
	for _, m := range []string{"POST", "PUT", "DELETE", "PATCH"} {
		req := httptest.NewRequest(m, "/healthz", nil)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code == http.StatusOK {
			t.Errorf("%s /healthz devolvió 200; el patrón de Go 1.22 debe devolver 405", m)
		}
	}
}

func TestRootIsPlainText(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest("GET", "/", nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, quiero 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("Content-Type = %q, quiero text/plain", ct)
	}
}

// Un panic en un handler no debe tumbar el proceso, y debe devolver 500 con la
// forma de error de la API.
func TestPanicBecomes500(t *testing.T) {
	var logbuf strings.Builder
	h := withRecover(slog.New(slog.NewTextHandler(&logbuf, nil)),
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			panic("boom")
		}))
	req := httptest.NewRequest("GET", "/x", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, quiero 500 tras el panic", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "internal_error") {
		t.Errorf("cuerpo = %q, quiero el código internal_error", rec.Body.String())
	}
	if !strings.Contains(logbuf.String(), "panic en handler") {
		t.Error("el panic debe quedar registrado en el log")
	}
}

// Si el handler ya respondió y luego entra en panic, no se puede enviar un 500
// encima: la respuesta ya está en el cable. Solo debe quedar en el log.
func TestPanicAfterHeadersDoesNotDoubleWrite(t *testing.T) {
	var logbuf strings.Builder
	h := withRecover(slog.New(slog.NewTextHandler(&logbuf, nil)),
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusTeapot)
			w.Write([]byte("ya亮了"))
			panic("boom tarde")
		}))
	req := httptest.NewRequest("GET", "/x", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusTeapot {
		t.Errorf("status = %d, quiero el 418 del handler, no un 500 encima", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "ya亮了") {
		t.Errorf("cuerpo = %q, el cuerpo original debe intacto", rec.Body.String())
	}
}

func TestWriteErrorShape(t *testing.T) {
	rec := httptest.NewRecorder()
	writeError(rec, http.StatusNotFound, "site_not_found", "no existe el sitio pagina9")

	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, quiero 404", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{`"error"`, `"code":"site_not_found"`, `"no existe el sitio pagina9"`} {
		if !strings.Contains(body, want) {
			t.Errorf("el cuerpo %q no contiene %q", body, want)
		}
	}
}
