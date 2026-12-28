// Package auth protege la API de AgentSites con un token Bearer y abre exceptuo-
// nalmente los endpoints que llevan su propia autenticación (healthz, webhook).
package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
)

// publicPaths son paths EXACTOS que el middleware deja pasar sin token. Cada uno
// tiene una razón:
//   - /healthz  lo consulta el orquestador de Docker y un monitor externo; no
//     puede llevar un secreto.
//   - /         texto plano con el nombre del servicio, para un `curl` de
//     diagnóstico. No revela estado de ningún sitio.
//   - /docs     la referencia de la API en HTML plano, sin JavaScript. No tiene
//     nada que proteger: solo muestra el contrato, que es público por definición
//     (el spec describe endpoints, no datos). Protegerla sería una molestia sin
//     ganancia.
//   - /openapi.yaml  el contrato en sí, misma razón que /docs.
//
// Ojo: comparación exacta, nunca HasPrefix. Con "/" como prefijo se abriría
// toda la API sin token.
var publicPaths = []string{"/healthz", "/", "/docs", "/openapi.yaml"}

// publicPrefixes son prefijos EXACTAMENTE de un nivel, para los assets. Se
// comprueban con "/" al final para que "/docs/" no arrastre al resto, y sin
// HasPrefix SECO para que "/docsfoo" no se abra.
//
// /_acceso/<slug> es la consulta de Caddy para los sitios privados: comprueba la
// contraseña del sitio, no un token.
var publicPrefixes = []string{"/docs/static/", "/_acceso/"}

// webhookSuffix identifica el endpoint de webhook, que se autentica con HMAC del
// cuerpo (mecanismo distinto, verificado en gitea/webhook.go). Es un sufijo y no
// un prefijo para que ningún otro endpoint se quede abierto por accidente.
const webhookSuffix = "/webhook"

// esPublico decide si un path queda fuera de la autenticación.
func esPublico(path string) bool {
	for _, p := range publicPaths {
		// Comparación EXACTA. Con HasPrefix, "/" abriría toda la API.
		if path == p {
			return true
		}
	}
	for _, p := range publicPrefixes {
		// Un prefijo solo cuenta si el resto es un segmento sin barras: así
		// "/docs/static/../../api/v1/sites" no se abre, y "/docs/static/x.js" sí.
		if strings.HasPrefix(path, p) {
			resto := path[len(p):]
			if resto != "" && !strings.Contains(resto, "/") && !strings.Contains(resto, "..") {
				return true
			}
		}
	}
	return esWebhookPath(path)
}

// esWebhookPath reconoce /api/v1/sites/<slug>/webhook y nada más.
//
// No basta con comprobar que el path acaba en "/webhook": "/api/v1/sites/webhook"
// también acaba así y no tiene sitio detrás. Con ese path abierto, quien añadiera
// después un handler ahí creería que ya está protegido por el middleware y no
// aría autenticación propia. Por eso se exige un segmento real entre medias, y ese
// segmento no puede contener barras: un slug no las tiene (lo valida el store).
func esWebhookPath(path string) bool {
	resto, ok := strings.CutPrefix(path, "/api/v1/sites/")
	if !ok {
		return false
	}
	// CutSuffix, no TrimSuffix: exige que el sufijo esté REALMENTE al final. Con
	// TrimSuffix, "/api/v1/sites/webhook" deja "webhook" (que no es un sufijo que
	// quitar, es todo) y la ruta se abriría sin tener sitio detrás.
	slug, ok := strings.CutSuffix(resto, webhookSuffix)
	if !ok {
		return false
	}
	return slug != "" && !strings.Contains(slug, "/")
}

// Opciones configura Proteger.
type Opciones struct {
	// Admin es el token de administrador (AGENTSITES_API_TOKEN). Vacío: nadie entra.
	Admin string
	// Agente devuelve la identidad del token de agente vigente con ese hash, o
	// nil si no hay ninguno. Opcional.
	Agente func(ctx context.Context, hash [32]byte) (*Identidad, error)
	// Limite frena los intentos fallidos. Opcional.
	Limite *Limite
}

type claveRol struct{}

type rol int

const (
	rolAdmin rol = iota + 1
	rolAgente
)

// Bearer exige `Authorization: Bearer <token>` con el token de administrador.
func Bearer(token string, next http.Handler) http.Handler {
	return Proteger(Opciones{Admin: token}, next)
}

// Proteger exige un token de administrador o de agente y deja el rol en el
// contexto para SoloAdmin.
//
// El token de administrador se compara en tiempo constante sobre su SHA-256: con
// `==`, el tiempo de respuesta delata cuántos bytes coinciden. Los de agente se
// buscan por hash, así que el tiempo no dice nada sobre el token presentado.
func Proteger(o Opciones, next http.Handler) http.Handler {
	var esperado [32]byte
	hayToken := o.Admin != ""
	if hayToken {
		esperado = sha256.Sum256([]byte(o.Admin))
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Se usa la ruta escapada: ServeMux enruta con ella. Con r.URL.Path, "%2F"
		// se decodifica a "/" y un path como …/x%2Fwebhook parecería público.
		if esPublico(r.URL.EscapedPath()) {
			next.ServeHTTP(w, r)
			return
		}

		// Sin token configurado no se autentica a nadie.
		if !hayToken {
			unauthorized(w, "el servicio no tiene token configurado")
			return
		}

		presentado, ok := extraerBearer(r.Header.Get("Authorization"))
		if !ok {
			rechazar(w, r, o.Limite, "falta la cabecera Authorization: Bearer <token>")
			return
		}

		recibido := sha256.Sum256([]byte(presentado))
		var quien rol
		var identidad Identidad
		if subtle.ConstantTimeCompare(recibido[:], esperado[:]) == 1 {
			quien, identidad = rolAdmin, Identidad{Nombre: ActorAdmin}
		} else if o.Agente != nil {
			agente, err := o.Agente(r.Context(), recibido)
			if err != nil {
				responder(w, http.StatusInternalServerError, "internal_error", "no se pudo comprobar el token")
				return
			}
			if agente != nil {
				quien, identidad = rolAgente, *agente
			}
		}
		if quien == 0 {
			rechazar(w, r, o.Limite, "token inválido")
			return
		}

		ctx := context.WithValue(r.Context(), claveRol{}, quien)
		next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, claveIdentidad{}, identidad)))
	})
}

// EsAdmin dice si la petición llegó con el token de administrador.
func EsAdmin(ctx context.Context) bool {
	quien, _ := ctx.Value(claveRol{}).(rol)
	return quien == rolAdmin
}

// SoloAdmin responde 403 a quien no sea administrador. Sin rol en el contexto
// también rechaza.
func SoloAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if quien, _ := r.Context().Value(claveRol{}).(rol); quien != rolAdmin {
			responder(w, http.StatusForbidden, "forbidden", "esta operación requiere el token de administrador")
			return
		}
		next(w, r)
	}
}

// rechazar cuenta el fallo y responde 401, o 429 si la IP ya se pasó.
func rechazar(w http.ResponseWriter, r *http.Request, l *Limite, msg string) {
	if l != nil {
		if espera, bloqueado := l.fallo(ipDe(r)); bloqueado {
			w.Header().Set("Retry-After", strconv.Itoa(int(espera.Seconds())+1))
			responder(w, http.StatusTooManyRequests, "too_many_requests", "demasiados intentos; espera un momento")
			return
		}
	}
	unauthorized(w, msg)
}

// extraerBearer saca el token de un header Authorization. Devuelve false si el
// esquema no es Bearer o si no hay token.
//
// El esquema se compara con EqualFold porque RFC 7235 dice que no distingue
// mayúsculas. Sobre el separador se es estricto: exactamente un espacio. La
// tentación es hacer `strings.TrimSpace(resto)` y con eso "Bearer   <token>"
// pasa, pero un parser laxo acaba aceptando formas que nadie pidió; y si mañana
// alguien mete un token con espacios, el TrimSpace lo truncaría en silencio y
// aceptaría algo que el cliente no cree haber enviado. Los tabs sí se toleran
// porque algunos clientes HTTP los usan como separador.
func extraerBearer(header string) (string, bool) {
	if header == "" {
		return "", false
	}
	esquema, resto, found := strings.Cut(header, " ")
	if !found {
		return "", false
	}
	if !strings.EqualFold(esquema, "Bearer") {
		return "", false
	}
	// Tras el espacio solo puede venir el token. Se quita un tab inicial si lo hay
	// (cliente tolerant) pero no más: un segundo espacio significa header mal formado.
	token := strings.TrimPrefix(resto, "	")
	if token == "" {
		return "", false
	}
	if strings.HasPrefix(token, " ") {
		return "", false // más de un espacio entre esquema y token
	}
	// Se quita el tab/salto final de la línea, que HTTP permite como OWS.
	token = strings.TrimRight(token, "	")
	if strings.ContainsAny(token, " 	\r\n") {
		return "", false
	}
	return token, true
}

// unauthorized escribe el 401. No distingue entre token ausente e incorrecto más
// de lo necesario: eso confirmaría que el token existe.
func unauthorized(w http.ResponseWriter, msg string) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="agentsites"`)
	responder(w, http.StatusUnauthorized, "unauthorized", msg)
}

// responder escribe un error con la forma de la API.
func responder(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{"code": code, "message": msg},
	})
}
