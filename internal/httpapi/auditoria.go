package httpapi

import (
	"context"
	"net/http"

	"agentsites/internal/auth"
)

// auditar deja en el log quién hizo qué. extra son pares clave-valor; nunca se
// pasan tokens, secretos ni contraseñas.
func (s *Server) auditar(ctx context.Context, accion, objetivo string, extra ...any) {
	s.log.Info("auditoría", append([]any{"accion", accion, "actor", auth.Actor(ctx), "objetivo", objetivo}, extra...)...)
}

// porSitio rechaza a un token restringido que pide un sitio fuera de su lista.
// Va antes de buscar el sitio, para no revelar cuáles existen.
func porSitio(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !auth.PermiteSitio(r.Context(), r.PathValue("slug")) {
			sitioNoPermitido(w)
			return
		}
		next(w, r)
	}
}

func sitioNoPermitido(w http.ResponseWriter) {
	writeError(w, http.StatusForbidden, "forbidden", "este token no tiene acceso a ese sitio")
}
