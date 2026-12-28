package httpapi

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"agentsites/internal/store"
)

// zipDe construye un zip en memoria. El orden de las entradas no importa para
// estos tests.
func zipDe(t *testing.T, entradas map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for nombre, contenido := range entradas {
		w, err := zw.Create(nombre)
		if err != nil {
			t.Fatalf("crear %q: %v", nombre, err)
		}
		if _, err := w.Write([]byte(contenido)); err != nil {
			t.Fatalf("escribir %q: %v", nombre, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("cerrar zip: %v", err)
	}
	return buf.Bytes()
}

// postUpload manda un zip como multipart/form-data con el campo `file`.
func postUpload(t *testing.T, s *Server, slug string, zipData []byte) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "sitio.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(zipData); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}

	r := httptest.NewRequest("POST", "/api/v1/sites/"+slug+"/upload", &buf)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	return rec
}

func crearSitioUpload(t *testing.T, s *Server, slug string) {
	t.Helper()
	if _, err := s.store.CreateSite(t.Context(), store.NewSiteParams{
		Slug: slug, SourceType: "upload", Subdir: ".", MaxVersions: 5, CreatedBy: "api",
	}); err != nil {
		t.Fatalf("crear sitio: %v", err)
	}
}

func TestUploadPublishesZip(t *testing.T) {
	s := newTestServerFull(t)
	crearSitioUpload(t, s, "pagina1")

	rec := postUpload(t, s, "pagina1", zipDe(t, map[string]string{
		"index.html":    "<h1>hecho</h1>",
		"assets/app.js": "console.log(1)",
	}))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, quiero 201: %s", rec.Code, rec.Body.String())
	}
	body := decode(t, rec)
	if v, _ := body["version"].(float64); v != 1 {
		t.Errorf("version = %v, quiero 1", body["version"])
	}
	if body["deployment_id"] == nil {
		t.Error("falta deployment_id para poder seguir/leer el log del deploy")
	}

	// El sitio queda publicado: current -> v/1 y sirve el index del zip.
	apunta, err := os.Readlink(filepath.Join(s.cfg.SitesDir, "pagina1", "current"))
	if err != nil {
		t.Fatalf("leer current: %v", err)
	}
	if apunta != "v/1" {
		t.Errorf("current -> %q, quiero v/1", apunta)
	}
	b, err := os.ReadFile(filepath.Join(s.cfg.SitesDir, "pagina1", "current", "index.html"))
	if err != nil {
		t.Fatalf("el index no está publicado: %v", err)
	}
	if string(b) != "<h1>hecho</h1>" {
		t.Errorf("index = %q", b)
	}

	// Y queda registrado como un deploy de tipo upload.
	recDep := do(t, s, "GET", "/api/v1/sites/pagina1/deployments", nil)
	deps := decode(t, recDep)["deployments"].([]any)
	if len(deps) != 1 {
		t.Fatalf("deploys = %d, quiero 1", len(deps))
	}
	d0 := deps[0].(map[string]any)
	if d0["status"] != "success" {
		t.Errorf("status = %v, quiero success", d0["status"])
	}
	if d0["trigger"] != "upload" {
		t.Errorf("trigger = %v, quiero upload", d0["trigger"])
	}
	if v, _ := d0["version"].(float64); v != 1 {
		t.Errorf("version del deploy = %v, quiero 1", d0["version"])
	}
}

func TestUploadRejectsPathTraversal(t *testing.T) {
	s := newTestServerFull(t)
	crearSitioUpload(t, s, "pagina1")

	rec := postUpload(t, s, "pagina1", zipDe(t, map[string]string{
		"index.html":   "ok",
		"../fuera.txt": "pwn",
	}))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, quiero 400: %s", rec.Code, rec.Body.String())
	}
	if code := decode(t, rec)["error"].(map[string]any)["code"]; code != "unsafe_zip" {
		t.Errorf("error.code = %v, quiero unsafe_zip", code)
	}
	// Nada publicado ni escrito fuera.
	if _, err := os.Stat(filepath.Join(s.cfg.SitesDir, "pagina1", "current")); err == nil {
		t.Error("un zip con traversal no debe publicar nada")
	}
	if _, err := os.Stat(filepath.Join(s.cfg.SitesDir, "fuera.txt")); err == nil {
		t.Error("el traversal escribió fuera del sitio")
	}
}

func TestUploadWithoutIndexFails(t *testing.T) {
	s := newTestServerFull(t)
	crearSitioUpload(t, s, "pagina1")

	rec := postUpload(t, s, "pagina1", zipDe(t, map[string]string{
		"otro.html": "no es un index",
	}))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, quiero 400: %s", rec.Code, rec.Body.String())
	}
	if code := decode(t, rec)["error"].(map[string]any)["code"]; code != "no_index" {
		t.Errorf("error.code = %v, quiero no_index", code)
	}
	// El deploy queda registrado como fallido, con su error.
	recDep := do(t, s, "GET", "/api/v1/sites/pagina1/deployments", nil)
	deps := decode(t, recDep)["deployments"].([]any)
	if len(deps) != 1 {
		t.Fatalf("deploys = %d, quiero 1 (el fallido también se registra)", len(deps))
	}
	d0 := deps[0].(map[string]any)
	if d0["status"] != "failed" {
		t.Errorf("status = %v, quiero failed", d0["status"])
	}
	if d0["version"] != nil {
		t.Errorf("un deploy fallido no debe tener versión: %v", d0["version"])
	}
	if msg, _ := d0["error"].(string); msg == "" {
		t.Error("el deploy fallido debe llevar su error")
	}
}

func TestUploadTooLargeIs413(t *testing.T) {
	dir := t.TempDir()
	cfg := testConfig(dir)
	cfg.MaxUploadBytes = 256 // diminuto, para no enviar medio giga
	s, err := New(cfg, testLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	crearSitioUpload(t, s, "pagina1")

	// Contenido incompresible: así el zip también supera el límite (con datos
	// repetidos Deflate lo dejaría en unos pocos bytes y no dispararía el tope).
	azar := make([]byte, 8192)
	if _, err := rand.Read(azar); err != nil {
		t.Fatal(err)
	}
	rec := postUpload(t, s, "pagina1", zipDe(t, map[string]string{"index.html": string(azar)}))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, quiero 413: %s", rec.Code, rec.Body.String())
	}
	if code := decode(t, rec)["error"].(map[string]any)["code"]; code != "upload_too_large" {
		t.Errorf("error.code = %v, quiero upload_too_large", code)
	}
}

func TestUploadMissingFileFieldIs400(t *testing.T) {
	s := newTestServerFull(t)
	crearSitioUpload(t, s, "pagina1")

	// Multipart válido pero sin el campo `file`.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormField("otro")
	fw.Write([]byte("x"))
	mw.Close()
	r := httptest.NewRequest("POST", "/api/v1/sites/pagina1/upload", &buf)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, quiero 400: %s", rec.Code, rec.Body.String())
	}
	if code := decode(t, rec)["error"].(map[string]any)["code"]; code != "missing_file" {
		t.Errorf("error.code = %v, quiero missing_file", code)
	}
}

func TestUploadUnknownSiteIs404(t *testing.T) {
	s := newTestServerFull(t)
	rec := postUpload(t, s, "noexiste", zipDe(t, map[string]string{"index.html": "ok"}))
	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, quiero 404", rec.Code)
	}
}

func TestUploadWithoutTokenIs401(t *testing.T) {
	s := newTestServerFull(t)
	crearSitioUpload(t, s, "pagina1")

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", "sitio.zip")
	fw.Write(zipDe(t, map[string]string{"index.html": "ok"}))
	mw.Close()
	r := httptest.NewRequest("POST", "/api/v1/sites/pagina1/upload", &buf)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	// Sin Authorization.
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, quiero 401", rec.Code)
	}
}
