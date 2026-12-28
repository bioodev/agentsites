package httpapi

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
)

// El spec y la referencia en HTML van embebidos en el binario: /docs tiene que
// funcionar sin salida a internet, así que no se usa ningún CDN.
//
//go:embed openapi.yaml
var specFS embed.FS

//go:embed static
var estaticosFS embed.FS

// handleOpenAPI sirve el contrato. Content-Type yaml: un cliente que lo descarga
// para parsearlo (o un generador de clientes) necesita saber que es YAML, no
// octet-stream.
func (s *Server) handleOpenAPI(w http.ResponseWriter, r *http.Request) {
	b, err := specFS.ReadFile("openapi.yaml")
	if err != nil {
		// No puede pasar en un binario bien construido: el embed falla al compilar.
		// Si llega aquí, el binario está corrupto.
		writeError(w, http.StatusInternalServerError, "internal_error", "el spec no está disponible")
		return
	}
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	// El spec cambia con cada despliegue; cachearlo haría que un cliente viera la
	// documentación vieja.
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Write(b)
}

// handleDocs sirve la documentación de la API en HTML plano.
//
// Sin JavaScript, a propósito. Antes /docs era swagger-ui, que arrancaba con un
// <script> inline: la CSP lo bloqueaba y la página salía en blanco, mientras los
// tests de HTTP daban verde. La UI de swagger se quitó del todo (avisos de
// seguridad en la versión embebida, y mismo origen que los sitios publicados).
//
// El contenido sale de docs.html, generado por scripts/generar-docs-html.py desde
// el propio openapi.yaml. Un test verifica que el número de operaciones del HTML
// coincide con el del spec, para que la página no pueda quedar vieja.
func (s *Server) handleDocs(w http.ResponseWriter, r *http.Request) {
	pagina, err := estaticosFS.ReadFile("static/docs.html")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "la documentación no está disponible")
		return
	}

	// El contenido viene de docs.html con el marcador ya sustituido por el
	// generador (scripts/generar-docs-html.py). Aquí no se toca nada: si el
	// generador no corrió, el marcador queda visible y un test lo detecta.

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// script-src 'none': la página no tiene scripts, y decirlo explícitamente es
	// más fuerte que no mencionarlo. style-src 'self' basta para el fichero de
	// estilos; el CSS no lleva nada incrustado, así que no hace falta
	// 'unsafe-inline'. base-uri y form-action cierran lo que una página de
	// documentación no necesita.
	w.Header().Set("Content-Security-Policy",
		"default-src 'self'; script-src 'none'; style-src 'self'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; form-action 'none'")
	w.Write(pagina)
}

// handleDocsStatic sirve la hoja de estilos de /docs desde el embed.
//
// El subpath se recorta antes de buscar en el FS y el nombre se valida: un
// nombre con ".." en un embed.FS no puede escapar (embed no tiene sistema de
// ficheros debajo), pero un path con .. en la URL sí puede llegar a log()
// rarezas o a una ruta distinta de la que se cree.
func (s *Server) handleDocsStatic(w http.ResponseWriter, r *http.Request) {
	nombre := strings.TrimPrefix(r.URL.Path, "/docs/static/")

	// Solo un archivo, sin directorios ni rutas.
	if nombre == "" || strings.Contains(nombre, "..") || strings.Contains(nombre, "/") {
		http.NotFound(w, r)
		return
	}

	sub, err := fs.Sub(estaticosFS, "static")
	if err != nil {
		http.NotFound(w, r)
		return
	}

	f, err := sub.Open(nombre)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		http.NotFound(w, r)
		return
	}

	switch {
	case strings.HasSuffix(nombre, ".js"):
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	case strings.HasSuffix(nombre, ".css"):
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	default:
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	// El nombre no cambia entre versiones: se revalida.
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	if r.Method != http.MethodHead {
		http.ServeContent(w, r, nombre, fi.ModTime(), f.(interface {
			Read([]byte) (int, error)
			Seek(int64, int) (int64, error)
		}))
	}
}
