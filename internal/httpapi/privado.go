package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"agentsites/internal/auth"
	"agentsites/internal/deploy"
	"agentsites/internal/store"
)

// reponerMarcas vuelve a crear las marcas de los sitios con clave, por si el
// volumen de sitios se restauró sin ellas. Nunca quita marcas: ante una base
// incompleta, el sitio queda cerrado en vez de público. Un sitio que no se puede
// marcar no detiene a los demás ni el arranque; se cuenta para /healthz.
func (s *Server) reponerMarcas(ctx context.Context) error {
	slugs, err := s.store.SlugsConSecreto(ctx, deploy.ClaveDeSitio)
	if err != nil {
		return err
	}
	for _, slug := range slugs {
		if err := s.agentsites.MarcarPrivado(slug); err != nil {
			s.log.Error("SITIO PRIVADO SIN PROTEGER: no se pudo crear su marca", "slug", slug, "err", err)
			s.sinMarca++
		}
	}
	return nil
}

// sitioOError busca el sitio de la ruta y responde el error si no está.
func (s *Server) sitioOError(w http.ResponseWriter, r *http.Request) (*store.Site, bool) {
	slug := r.PathValue("slug")
	site, err := s.store.GetSite(r.Context(), slug)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "site_not_found", "no existe el sitio "+slug)
		return nil, false
	}
	if err != nil {
		s.log.Error("leer sitio", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "no se pudo leer el sitio")
		return nil, false
	}
	return site, true
}

// Las dos operaciones toman el candado con el que se abren los deploys y se
// borran sitios, para que base y marca no se crucen entre peticiones.
func (s *Server) handlePonerClave(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "el cuerpo debe ser JSON con \"password\"")
		return
	}
	// El hash es lento: se calcula antes de tomar el candado.
	hash, err := auth.HashClave(req.Password)
	if errors.Is(err, auth.ErrClaveInvalida) {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if err != nil {
		s.log.Error("calcular el hash", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "no se pudo proteger el sitio")
		return
	}

	s.service.abrir.Lock()
	defer s.service.abrir.Unlock()
	site, ok := s.sitioOError(w, r)
	if !ok {
		return
	}
	// Primero la marca: si luego falla la base, el sitio queda cerrado.
	err = s.agentsites.MarcarPrivado(site.Slug)
	if err == nil {
		err = s.store.SetSecret(r.Context(), site.ID, deploy.ClaveDeSitio, string(hash))
	}
	if err != nil {
		s.log.Error("poner clave", "slug", site.Slug, "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error",
			"no se pudo proteger el sitio; puede haber quedado cerrado: reintenta o quita la contraseña")
		return
	}
	s.auditar(r.Context(), "sitio.clave.poner", site.Slug)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleQuitarClave(w http.ResponseWriter, r *http.Request) {
	s.service.abrir.Lock()
	defer s.service.abrir.Unlock()
	site, ok := s.sitioOError(w, r)
	if !ok {
		return
	}
	// Primero la base: si falla la marca, el sitio queda cerrado.
	err := s.store.DeleteSecret(r.Context(), site.ID, deploy.ClaveDeSitio)
	if err == nil {
		err = s.agentsites.QuitarMarcaPrivado(site.Slug)
	}
	if err != nil {
		s.log.Error("quitar clave", "slug", site.Slug, "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "no se pudo quitar la contraseña")
		return
	}
	s.auditar(r.Context(), "sitio.clave.quitar", site.Slug)
	w.WriteHeader(http.StatusNoContent)
}

// handleAcceso responde a la consulta forward_auth de Caddy sobre un sitio
// privado: 204 deja pasar; cualquier otra respuesta llega tal cual al visitante.
// Solo se consulta si el sitio tiene la marca, así que no tener clave guardada es
// una incoherencia y se rechaza.
func (s *Server) handleAcceso(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")

	var hash string
	site, err := s.store.GetSite(r.Context(), r.PathValue("slug"))
	if err == nil {
		hash, err = s.store.GetSecret(r.Context(), site.ID, deploy.ClaveDeSitio)
	}
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusForbidden, "forbidden", "este sitio no está disponible")
		return
	}
	if err != nil {
		s.log.Error("comprobar acceso al sitio", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "no se pudo comprobar el acceso")
		return
	}

	// El usuario no se usa: hay una contraseña por sitio.
	if _, clave, ok := r.BasicAuth(); ok {
		ip := auth.IPDe(r)
		entra, espera := s.claves.Verificar(ip, site.Slug, []byte(hash), clave)
		switch {
		case entra:
			w.WriteHeader(http.StatusNoContent)
			return
		case espera > 0:
			w.Header().Set("Retry-After", strconv.Itoa(int(espera.Seconds())+1))
			writeError(w, http.StatusTooManyRequests, "too_many_requests", "demasiados intentos; espera un momento")
			return
		}
		s.log.Warn("contraseña de sitio incorrecta", "slug", site.Slug, "ip", ip)
	}
	// El slug solo admite minúsculas, dígitos y guiones: va seguro entre comillas.
	w.Header().Set("WWW-Authenticate", `Basic realm="agentsites `+site.Slug+`", charset="UTF-8"`)
	writeError(w, http.StatusUnauthorized, "unauthorized", "este sitio requiere contraseña")
}
