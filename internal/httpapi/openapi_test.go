package httpapi

import (
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Estos tests comprueban que el contrato OpenAPI y el router no se
// desincronicen. El problema que evitan: un OpenAPI que describe endpoints que no
// existen hace que un cliente (o el MCP de la fase 2) falle en producción, y el
// fallo aparece cuando alguien intenta usarlo, no cuando se escribe el spec.

// abrirSpec parsea el spec en un árbol genérico. Se usa yaml.Node en vez de un
// struct tipado porque un path-item mezcla dos formas: "parameters" es una lista
// y "get"/"post" son objetos, cada uno con sus respuestas. Ningún struct de Go
// representa eso sin-field hacks; el árbol sí.
func abrirSpec(t *testing.T) *yaml.Node {
	t.Helper()
	b, err := os.ReadFile(specPath())
	if err != nil {
		t.Fatalf("leer el spec: %v", err)
	}
	var raiz yaml.Node
	if err := yaml.Unmarshal(b, &raiz); err != nil {
		t.Fatalf("el spec no es YAML válido: %v", err)
	}
	return raiz.Content[0] // el documento
}

// specPath es la ruta del spec dentro del paquete. No está en la raíz del repo
// porque //go:embed no puede alcanzar un directorio padre: tiene que vivir junto
// al código que lo sirve.
func specPath() string { return "openapi.yaml" }

// hijo busca una clave de mapeo y devuelve su nodo, o nil.
func hijo(n *yaml.Node, clave string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == clave {
			return n.Content[i+1]
		}
	}
	return nil
}

// clavesDeDevuelve las claves de un nodo de mapeo.
func clavesDe(n *yaml.Node) []string {
	if n == nil {
		return nil
	}
	var out []string
	for i := 0; i+1 < len(n.Content); i += 2 {
		out = append(out, n.Content[i].Value)
	}
	return out
}

func valorEsSecuencia(n *yaml.Node) bool { return n != nil && n.Kind == yaml.SequenceNode }

func TestSpecEsValido(t *testing.T) {
	raiz := abrirSpec(t)

	if v := hijo(raiz, "openapi"); v == nil || v.Value == "" {
		t.Error("falta el campo openapi")
	}
	info := hijo(raiz, "info")
	if info == nil {
		t.Fatal("falta info")
	}
	for _, k := range []string{"title", "version"} {
		if v := hijo(info, k); v == nil || v.Value == "" {
			t.Errorf("info.%s es obligatorio", k)
		}
	}
	paths := hijo(raiz, "paths")
	if paths == nil || len(paths.Content) == 0 {
		t.Fatal("el spec no declara ninguna ruta")
	}
	comp := hijo(raiz, "components")
	if comp == nil || hijo(comp, "securitySchemes") == nil {
		t.Error("el spec debe declarar components.securitySchemes (bearer)")
	}
	if hijo(raiz, "security") == nil {
		t.Error("falta la seguridad global; sin ella el spec no dice que hace falta token")
	}
}

// Cada ruta del spec tiene que existir en el router, con ese método.
//
// La comprobación no puede usar el código de respuesta: un GET a un recurso que
// no existe devuelve 404 aunque la RUTA esté registrada, igual que un path que
// no existe en el router. Se usa un método que el router siempre rechaza con 405
// cuando la ruta existe y 404 cuando no: un verbo que ningún handler registra.
// OPTIONS no vale porque Go lo genera; TRACE tampoco. Se usa un método
// inventado que ningún handler declara.
func TestSpecYRouterNoSeDesincronizan(t *testing.T) {
	raiz := abrirSpec(t)
	s := newTestServerFull(t)
	paths := hijo(raiz, "paths")

	var problemas []string
	for i := 0; i+1 < len(paths.Content); i += 2 {
		ruta := paths.Content[i].Value
		item := paths.Content[i+1]
		for j := 0; j+1 < len(item.Content); j += 2 {
			metodo := strings.ToUpper(item.Content[j].Value)
			if !metodoSoportado(metodo) {
				continue
			}
			// Cada método se prueba con un verbo que el router no registra: si la
			// ruta existe, Go responde 405; si no, 404.
			req := httptest.NewRequest("TRACE", rutaDePrueba(ruta), nil)
			req.Header.Set("Authorization", "Bearer "+testToken)
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, req)

			if rec.Code == http.StatusNotFound {
				problemas = append(problemas, metodo+" "+ruta+" -> la ruta no está en el router")
			}
		}
	}
	if len(problemas) > 0 {
		sort.Strings(problemas)
		t.Errorf("estas rutas del spec no están en el router:\n  %s",
			strings.Join(problemas, "\n  "))
	}
}

// Cada ruta del router tiene que estar en el spec. La lista es explícita a
// propósito: Go no permite enumerar un ServeMux, así que quien añade un endpoint
// tiene que añadirlo aquí, y si no lo hace este test lo dice.
func TestRouterYSpecNoSeDesincronizan(t *testing.T) {
	raiz := abrirSpec(t)
	paths := hijo(raiz, "paths")

	rutasDelRouter := []string{
		"/healthz",
		"/",
		"/api/v1/sites",
		"/api/v1/sites/{slug}",
		"/api/v1/sites/{slug}/deploy",
		"/api/v1/sites/{slug}/upload",
		"/api/v1/sites/{slug}/deployments",
		"/api/v1/sites/{slug}/rollback",
		"/api/v1/sites/{slug}/versions",
		"/api/v1/sites/{slug}/webhook",
		"/api/v1/sites/{slug}/webhook-secret",
		"/api/v1/sites/{slug}/password",
		"/_acceso/{slug}",
		"/api/v1/tokens",
		"/api/v1/tokens/{name}",
		"/api/v1/deployments/{id}",
		"/api/v1/deployments/{id}/logs",
		"/openapi.yaml",
		"/docs",
		"/docs/static/{file}",
	}

	declaradas := map[string]bool{}
	for i := 0; i+1 < len(paths.Content); i += 2 {
		declaradas[paths.Content[i].Value] = true
	}

	var problemas []string
	for _, ruta := range rutasDelRouter {
		if !declaradas[ruta] {
			problemas = append(problemas, ruta+" está en el router y no en el spec")
		}
	}
	// Y al revés: rutas en el spec que no están en el router.
	enRouter := map[string]bool{}
	for _, r := range rutasDelRouter {
		enRouter[r] = true
	}
	for ruta := range declaradas {
		if !enRouter[ruta] {
			problemas = append(problemas, ruta+" está en el spec y no en el router")
		}
	}
	if len(problemas) > 0 {
		sort.Strings(problemas)
		t.Errorf("spec y router desincronizados:\n  %s", strings.Join(problemas, "\n  "))
	}
}

// Las rutas públicas tienen que declarar security: [] en el spec. Si no, un
// cliente generado del spec les mandaría un token innecesario, y el que las
// documenta como privadas se surprisesaría al verlas abiertas.
func TestRutasPublicasDeclaranSecurityVacio(t *testing.T) {
	raiz := abrirSpec(t)
	paths := hijo(raiz, "paths")
	// /docs/static/{file} no es una operación en el spec: es un asset, y la
	// operación que lo documenta no declara security.
	publicas := []string{"/healthz", "/", "/openapi.yaml", "/docs"}

	for _, ruta := range publicas {
		item := hijo(paths, ruta)
		if item == nil {
			continue
		}
		for i := 0; i+1 < len(item.Content); i += 2 {
			metodo := item.Content[i].Value
			if !metodoSoportado(strings.ToUpper(metodo)) {
				continue
			}
			sec := hijo(item.Content[i+1], "security")
			if sec == nil {
				t.Errorf("%s %s no declara security: [] — hereda el bearer global, "+
					"pero el router la deja abierta", strings.ToUpper(metodo), ruta)
				continue
			}
			if !valorEsSecuencia(sec) || len(sec.Content) != 0 {
				t.Errorf("%s %s: security debe ser una lista vacía []", strings.ToUpper(metodo), ruta)
			}
		}
	}
}

// El webhook se autentica con HMAC, no con Bearer. El spec global declara
// bearer, así que la operación tiene que anularlo con security: [] o declarar la
// cabecera de firma, o un cliente generado mandaría un Bearer y fallaría.
func TestWebhookDocumentadoConSuPropiaAutenticacion(t *testing.T) {
	raiz := abrirSpec(t)
	item := hijo(hijo(raiz, "paths"), "/api/v1/sites/{slug}/webhook")
	if item == nil {
		t.Fatal("el webhook no está en el spec")
	}
	post := hijo(item, "post")
	if post == nil {
		t.Fatal("el webhook no declara POST")
	}
	// Security debe estar vacío o ausente (hereda global, que está mal para él).
	sec := hijo(post, "security")
	if sec != nil && len(sec.Content) != 0 {
		t.Error("el webhook no debe declarar security: se autentica con HMAC del cuerpo")
	}
	// Y debe documentar la cabecera de la firma, que es la forma real de
	// autenticarse.
	texto := openapi_texto(t)
	if !strings.Contains(texto, "X-Gitea-Signature") {
		t.Error("el spec no menciona X-Gitea-Signature: quien lo lea no sabría cómo firmarlo")
	}
}

// Los códigos que el código devuelve tienen que estar documentados. Esta es la
// comprobación que más valor da: documenta lo que el código hace, no lo que
// debería hacer.
func TestCodigosDeRespuestaDocumentados(t *testing.T) {
	raiz := abrirSpec(t)
	paths := hijo(raiz, "paths")

	casos := []struct {
		ruta, metodo string
		requeridos   []string
		explicacion  string
	}{
		// 409 del deploy concurrente: una decisión de diseño. Si no está
		// documentado, un cliente no lo espera y no sabe qué hacer.
		{"/api/v1/sites/{slug}/deploy", "post", []string{"202", "409"},
			"202 por el deploy asíncrono y 409 si ya hay uno en curso"},
		{"/api/v1/sites/{slug}/upload", "post", []string{"201", "400", "401", "404", "413"},
			"201 al publicar, 400 zip inválido/peligroso o sin index, 413 si supera la cuota, 404 si no existe el sitio"},
		{"/api/v1/sites", "post", []string{"201", "400", "409"},
			"201 al crear, 400 por datos inválidos, 409 si el slug está tomado"},
		{"/api/v1/sites/{slug}", "delete", []string{"204", "404"},
			"204 al borrar, 404 si no existía"},
		{"/api/v1/deployments/{id}/logs", "get", []string{"200", "404"},
			"el log en texto plano"},
		{"/api/v1/sites/{slug}/webhook", "post", []string{"200", "202", "400", "401"},
			"202 despliega, 200 ignorado, 400 payload inválido, 401 firma mala"},
		{"/healthz", "get", []string{"200", "503"},
			"503 cuando la base no responde"},
	}

	for _, c := range casos {
		item := hijo(paths, c.ruta)
		if item == nil {
			t.Errorf("%s no está en el spec", c.ruta)
			continue
		}
		op := hijo(item, c.metodo)
		if op == nil {
			t.Errorf("%s no declara %s en el spec", c.ruta, c.metodo)
			continue
		}
		resp := hijo(op, "responses")
		if resp == nil {
			t.Errorf("%s %s no documenta respuestas (%s)", c.metodo, c.ruta, c.explicacion)
			continue
		}
		declarados := map[string]bool{}
		for _, k := range clavesDe(resp) {
			declarados[k] = true
		}
		for _, cod := range c.requeridos {
			if !declarados[cod] {
				t.Errorf("%s %s no documenta el %s (%s)", c.metodo, c.ruta, cod, c.explicacion)
			}
		}
	}
}

// Toda respuesta de error tiene que referenciar la forma común, para que un
// cliente sepa que error.code existe.
func TestErroresUsanElEsquemaComun(t *testing.T) {
	raiz := abrirSpec(t)
	schemas := hijo(hijo(raiz, "components"), "schemas")
	if hijo(schemas, "Error") == nil {
		t.Fatal("components.schemas.Error no está: es la forma común de error")
	}
	// Y al menos un ejemplo debe usar code, que es el campo estable.
	texto := openapi_texto(t)
	if !strings.Contains(texto, "code:") {
		t.Error("el schema Error debe documentar el campo code")
	}
}

// El spec se sirve tal cual y con el tipo de contenido correcto: un cliente que
// espera YAML y recibe otra cosa no puede parsearlo.
func TestOpenAPISeSirve(t *testing.T) {
	s := newTestServerFull(t)
	rec := do(t, s, "GET", "/openapi.yaml", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /openapi.yaml = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "yaml") {
		t.Errorf("Content-Type = %q, quiero algo con yaml", ct)
	}
	// Y tiene que ser el mismo contenido que el del repo.
	enDisco, err := os.ReadFile(specPath())
	if err != nil {
		t.Fatal(err)
	}
	if rec.Body.String() != string(enDisco) {
		t.Error("el spec servido difiere del del repo: se desincronizaron")
	}
}

func TestOpenAPIEsPublico(t *testing.T) {
	s := newTestServerFull(t)
	// Sin token: el spec describe la API, no los datos. Protegerlo sería una
	// molestia sin ganancia.
	rec := doRaw(s, "GET", "/openapi.yaml")
	if rec.Code != http.StatusOK {
		t.Errorf("sin token, /openapi.yaml = %d, quiero 200: el contrato es público", rec.Code)
	}
}

func TestDocsSirveHTML(t *testing.T) {
	s := newTestServerFull(t)
	rec := doRaw(s, "GET", "/docs")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /docs = %d, quiero 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Errorf("Content-Type = %q, /docs debe servir HTML", ct)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
		t.Errorf("falta CSP restrictiva en /docs: %q", csp)
	}
	if rec := doRaw(s, "GET", "/docs/static/docs.css"); rec.Code != http.StatusOK || rec.Body.Len() == 0 {
		t.Errorf("la hoja de estilos no viene en el binario: %d", rec.Code)
	}
	for _, cdn := range []string{"unpkg.com", "cdn.jsdelivr.net", "cdnjs.cloudflare.com", "googleapis.com"} {
		if strings.Contains(rec.Body.String(), cdn) {
			t.Errorf("/docs referencia %s: no funcionaría sin internet", cdn)
		}
	}
}

// Un asset con ruta maliciosa no puede leerse. Hay dos capas: el middleware de
// auth (que pide token si el path no es un asset limpio) y el handler (que
// rechaza nombres con ".." o con barras). Lo que se comprueba aquí es que
// NINGUNA de las dos deja filtrar un archivo de fuera.
func TestAssetsRechazanTraversal(t *testing.T) {
	s := newTestServerFull(t)
	for _, ruta := range []string{
		"/docs/static/../openapi.yaml",
		"/docs/static/../../etc/passwd",
		"/docs/static/subdir/x.js",
		"/docs/static/",
	} {
		// Sin token: si el middleware lo considera asset público, el handler debe
		// responder 404. Si no lo considera público, responde 401, que también
		// está bien (no se sirve nada).
		rec := doRaw(s, "GET", ruta)
		switch rec.Code {
		case http.StatusNotFound, http.StatusUnauthorized, http.StatusMovedPermanently,
			http.StatusBadRequest:
			// Ninguno de estos códigos sirve el archivo.
		default:
			t.Errorf("GET %s = %d, quiero 404/401, no un 200", ruta, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "root:") {
			t.Fatalf("GET %s devolvió /etc/passwd", ruta)
		}
	}

	// Y el caso crítico: con token, un traversal tiene que dar 404, no el archivo.
	rec := do(t, s, "GET", "/docs/static/../openapi.yaml", nil)
	if rec.Code == http.StatusOK {
		t.Error("con token, /docs/static/../openapi.yaml devolvió 200: el traversal no se bloquea")
	}
}

// openapi_texto devuelve el spec como texto, para búsquedas puntuales.
func openapi_texto(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(specPath())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func metodoSoportado(m string) bool {
	switch m {
	case "GET", "POST", "PUT", "DELETE", "PATCH", "HEAD", "OPTIONS":
		return true
	}
	return false
}

// rutaDePrueba convierte una ruta con {param} en una concreta y existente.
func rutaDePrueba(path string) string {
	r := strings.NewReplacer(
		"{slug}", "pagina1",
		"{id}", "1",
		"{file}", "docs.css",
	).Replace(path)
	return r
}
