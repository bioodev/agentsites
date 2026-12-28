package httpapi

import (
	"net/http"
	"testing"
)

var rutasDocs = []string{"/docs", "/docs/static/docs.css", "/openapi.yaml"}

// Sin activarla, la documentación no se publica.
func TestDocsApagada(t *testing.T) {
	cfg := testConfig(t.TempDir())
	cfg.DocsEnabled = false
	s, err := New(cfg, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	for _, ruta := range rutasDocs {
		if code := doRaw(s, http.MethodGet, ruta).Code; code != http.StatusNotFound {
			t.Errorf("GET %s = %d, quiero 404", ruta, code)
		}
	}
}

func TestDocsActivada(t *testing.T) {
	cfg := testConfig(t.TempDir())
	cfg.DocsEnabled = true
	s, err := New(cfg, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	for _, ruta := range rutasDocs {
		if code := doRaw(s, http.MethodGet, ruta).Code; code != http.StatusOK {
			t.Errorf("GET %s = %d, quiero 200", ruta, code)
		}
	}
}
