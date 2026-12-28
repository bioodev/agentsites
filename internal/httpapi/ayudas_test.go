package httpapi

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
)

// subir publica un zip con esos archivos usando el token dado.
func subir(t *testing.T, s *Server, token, slug string, archivos map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var comprimido, cuerpo bytes.Buffer
	z := zip.NewWriter(&comprimido)
	for nombre, contenido := range archivos {
		w, err := z.Create(nombre)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(contenido))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	m := multipart.NewWriter(&cuerpo)
	parte, err := m.CreateFormFile("file", "sitio.zip")
	if err != nil {
		t.Fatal(err)
	}
	parte.Write(comprimido.Bytes())
	m.Close()

	r := httptest.NewRequest(http.MethodPost, "/api/v1/sites/"+slug+"/upload", &cuerpo)
	r.Header.Set("Content-Type", m.FormDataContentType())
	r.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	return rec
}

// idDeploy lee deployment_id de una respuesta.
func idDeploy(t *testing.T, rec *httptest.ResponseRecorder) int64 {
	t.Helper()
	var out struct {
		ID int64 `json:"deployment_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.ID == 0 {
		t.Fatalf("sin deployment_id: %s", rec.Body.String())
	}
	return out.ID
}
