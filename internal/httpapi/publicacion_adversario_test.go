package httpapi

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"agentsites/internal/store"
)

// Pruebas adversarias de publicación por la API: slugs, carreras y cuotas.

func TestAdversarioSlugsPeligrosos(t *testing.T) {
	s := newTestServerFull(t)
	for _, slug := range []string{
		"", ".", "..", ".git", ".well-known", "a/b", "a%2fb", `a\b`, "A", "a b", "-a", "a-",
		"a\x00", "a\n", "ａ", strings.Repeat("a", 64),
	} {
		rec := do(t, s, "POST", "/api/v1/sites", map[string]string{"slug": slug, "source_type": "upload"})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("slug %q = %d, quiero 400", slug, rec.Code)
		}
	}
}

// Caddy manda /api, /healthz y /docs* a la API: un sitio con esos nombres se
// crea y publica pero nunca se sirve, y ocupa rutas del propio servicio.
func TestAdversarioSlugsReservados(t *testing.T) {
	s := newTestServerFull(t)
	for _, slug := range []string{"api", "healthz", "docs", "docs-mio"} {
		rec := do(t, s, "POST", "/api/v1/sites", map[string]string{"slug": slug, "source_type": "upload"})
		if rec.Code == http.StatusCreated {
			t.Errorf("se creó el sitio reservado %q", slug)
		}
	}
}

// Subidas simultáneas al mismo sitio: solo 201 o 409, nunca 500. La carrera es
// intermitente, así que se repite en varias rondas.
func TestAdversarioSubidasConcurrentes(t *testing.T) {
	s := newTestServerFull(t)
	zip := zipDe(t, map[string]string{"index.html": "x"})
	for ronda := 0; ronda < 20 && !t.Failed(); ronda++ {
		slug := "pagina" + strconv.Itoa(ronda)
		crearSitioUpload(t, s, slug)
		var wg sync.WaitGroup
		var mu sync.Mutex
		codigos := map[int]int{}
		listo := make(chan struct{})
		for i := 0; i < 12; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-listo
				rec := postUpload(t, s, slug, zip)
				mu.Lock()
				codigos[rec.Code]++
				mu.Unlock()
			}()
		}
		close(listo)
		wg.Wait()
		for c, n := range codigos {
			if c != http.StatusCreated && c != http.StatusConflict {
				t.Errorf("ronda %d: %d respuestas %d (códigos: %v)", ronda, n, c, codigos)
			}
		}
	}
}

// max_versions lo elige quien crea el sitio: sin tope, la rotación se anula y el
// disco se llena.
func TestAdversarioMaxVersionsSinTope(t *testing.T) {
	s := newTestServerFull(t)
	agente := crearToken(t, s, "agente")
	rec := con(s, agente, "POST", "/api/v1/sites",
		`{"slug":"gordo","source_type":"upload","max_versions":1000000000}`)
	if rec.Code == http.StatusCreated && strings.Contains(rec.Body.String(), `"max_versions":1000000000`) {
		t.Errorf("el agente fijó max_versions=1000000000: %s", rec.Body)
	}
}

// Decisión de diseño (sin permisos por sitio): el agente reemplaza el contenido
// de un sitio que creó el administrador. Se registra, no falla.
func TestAdversarioRiesgoAgentePisaCualquierSitio(t *testing.T) {
	s := newTestServerFull(t)
	crearSitio(t, s, "del-admin")
	agente := crearToken(t, s, "agente")
	rec := subirComo(t, s, agente, "del-admin", zipDe(t, map[string]string{"index.html": "cambiado"}))
	t.Logf("subida del agente sobre sitio ajeno: %d", rec.Code)
}

func subirComo(t *testing.T, s *Server, token, slug string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "sitio.zip")
	if err != nil {
		t.Fatal(err)
	}
	fw.Write(data)
	mw.Close()
	r := httptest.NewRequest("POST", "/api/v1/sites/"+slug+"/upload", &buf)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	return rec
}

// Un reinicio brusco deja el deploy en 'running' y nada lo cierra: el sitio
// queda bloqueado con 409 para siempre.
func TestAdversarioDeployHuerfanoBloqueaElSitio(t *testing.T) {
	cfg := testConfig(t.TempDir())
	s, err := New(cfg, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	crearSitioUpload(t, s, "pagina1")
	site, err := s.store.GetSite(t.Context(), "pagina1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.StartDeployment(t.Context(), store.StartParams{
		SiteID: site.ID, Slug: site.Slug, Trigger: "upload",
	}); err != nil {
		t.Fatal(err)
	}
	s.Close() // el proceso muere sin cerrar el deploy

	s2, err := New(cfg, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	rec := postUpload(t, s2, "pagina1", zipDe(t, map[string]string{"index.html": "x"}))
	if rec.Code != http.StatusCreated {
		t.Errorf("tras reiniciar, subir = %d: %s", rec.Code, rec.Body)
	}
}
