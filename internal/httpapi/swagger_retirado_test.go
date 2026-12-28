package httpapi

import (
	"net/http"
	"strings"
	"testing"
)

// La UI de swagger se quitó: la versión embebida tenía avisos de seguridad y
// compartía origen con los sitios publicados. /docs (sin JavaScript) se queda.
func TestSwaggerUIRetirada(t *testing.T) {
	s := newTestServerFull(t)
	for _, ruta := range []string{"/docs/swagger", "/docs/static/swagger-ui-bundle.js", "/docs/static/swagger-ui.css"} {
		if rec := do(t, s, http.MethodGet, ruta, nil); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, quiero 404", ruta, rec.Code)
		}
	}
	if strings.Contains(docsHTML(t), "/docs/swagger") {
		t.Error("/docs sigue enlazando a la UI retirada")
	}
}
