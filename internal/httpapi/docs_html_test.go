package httpapi

import (
	"net/http"
	"net/http/httptest"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// These tests cover the contract between the OpenAPI spec and the HTML
// documentation. The HTML is generated, and a generated page that gets stale is
// worse than a handwritten one: the site stays up, the endpoint is missing, and
// nobody notices. So the check is that the generator was run.

func TestDocsNoEsSwaggerUI(t *testing.T) {
	// /docs no puede depender de JavaScript. La versión anterior embebía
	// swagger-ui y salía en blanco: la CSP `script-src 'self'` prohíbe un
	// <script> inline, que es justo como arrancaba la UI. curl no aplica CSP, así
	// que ningún test de HTTP lo detectó.
	//
	// Lo que se busca son etiquetas REALES, no la palabra: el comentario que
	// explica el motivo menciona `<script>` a propósito, y la nota del pie cita el
	// nombre del bundle. Contar eso como dependencia sería un falso positivo que
	// obligaría a borrar la explicación. Se quitan los comentarios antes de
	// buscar, que es lo que un navegador también ignora.
	pagina := sinComentarios(docsHTML(t))

	if regexp.MustCompile(`<script[\s>]`).MatchString(pagina) {
		t.Error("/docs contiene un <script>: la página depende de JavaScript y " +
			"volvió a depender de la CSP")
	}
	// El nombre del bundle puede aparecer en un texto, pero no en un src/href.
	if regexp.MustCompile(`(?:src|href)\s*=\s*["'][^"']*swagger-ui-bundle`).MatchString(pagina) {
		t.Error("/docs carga el bundle de swagger-ui")
	}
	// Y tampoco un manejador en línea: on*="..." ejecuta sin un <script>.
	if regexp.MustCompile(`<[a-zA-Z][^>]*\son[a-z]+\s*=\s*["']`).MatchString(pagina) {
		t.Error("/docs tiene un manejador de evento en línea: también es JavaScript")
	}
	// La CSP servida tiene que prohibir los scripts, no solo permitir los del
	// propio origen.
	if !strings.Contains(cspDe(t, "/docs"), "script-src 'none'") {
		t.Error("la CSP de /docs no prohíbe los scripts")
	}
}

func TestDocsSirveLaReferencia(t *testing.T) {
	pagina := docsHTML(t)

	for _, quiere := range []string{
		"<h2>Operaciones</h2>",
		"<h2>Esquemas</h2>",
		"/api/v1/sites",
		"Authorization: Bearer",
	} {
		if !strings.Contains(pagina, quiere) {
			t.Errorf("la documentación no menciona %q", quiere)
		}
	}

	// El marcador sin sustituir significaría que docs.html se editó a mano y el
	// generador no se ha vuelto a correr: la página quedaría a medias.
	if strings.Contains(pagina, "{{CONTENIDO}}") {
		t.Error("queda el marcador {{CONTENIDO}}: falta correr el generador")
	}
}

// TestDocsCoincideConElSpec es el test que importa: el número de operaciones en el
// HTML tiene que ser el del spec. Si alguien añade un endpoint y no regenera,
// este test falla en vez de dejar la página mintiendo.
func TestDocsCoincideConElSpec(t *testing.T) {
	pagina := docsHTML(t)

	enSpec := 0
	for _, m := range []string{"get", "post", "put", "patch", "delete"} {
		enSpec += strings.Count(strings.ToLower(specText(t)), "\n    "+m+":")
	}

	// El HTML lleva cada operación dos veces: en la tabla resumen y en el
	// <details> con el detalle. Se cuentan los <summary>, que es una vez cada una.
	re := regexp.MustCompile(`<span class="m m-[a-z]+">[A-Z]+</span> <code>`)
	enHTML := len(re.FindAllString(pagina, -1))

	if enSpec == 0 {
		t.Fatal("el spec no tiene operaciones: el test no mediría nada")
	}
	if enHTML != enSpec {
		t.Errorf("la documentación tiene %d operaciones y el spec declara %d: "+
			"falta correr scripts/generar-docs-html.py", enHTML, enSpec)
	}
}

// TestGeneradorEsIdempotente: correrlo dos veces tiene que dar el mismo HTML. Si no,
// la página cambia en cada regeneración y el diff se llena de ruido.
func TestGeneradorEsIdempotente(t *testing.T) {
	antes := docsHTML(t)

	cmd := exec.Command("python3", "../../scripts/generar-docs-html.py")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("el generador no se puede correr aquí (falta PyYAML?): %v\n%s", err, out)
	}

	despues := docsHTML(t)
	if antes != despues {
		t.Error("el generador no es idempotente: regenerar cambió el HTML")
	}
}

func docsHTML(t *testing.T) string {
	t.Helper()
	b, err := estaticosFS.ReadFile("static/docs.html")
	if err != nil {
		t.Fatalf("no se puede leer static/docs.html: %v", err)
	}
	return string(b)
}

// sinComentarios quita <!-- ... -->. Lo que se busca son dependencias reales de
// JavaScript, y un navegador no ejecuta lo que está dentro de un comentario: un
// comentario que explica por qué se quitó el JavaScript no puede contar como
// JavaScript. Sin este helper el test que protege la página da un falso positivo
// sobre su propia documentación.
func sinComentarios(h string) string {
	re := regexp.MustCompile(`(?s)<!--.*?-->`)
	return re.ReplaceAllString(h, "")
}

func specText(t *testing.T) string {
	t.Helper()
	b, err := specFS.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatalf("no se puede leer openapi.yaml: %v", err)
	}
	return string(b)
}

func cspDe(t *testing.T, ruta string) string {
	t.Helper()
	s := newTestServer(t)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, ruta, nil))
	return rec.Header().Get("Content-Security-Policy")
}
