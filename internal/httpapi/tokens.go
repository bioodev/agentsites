package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"agentsites/internal/auth"
	"agentsites/internal/store"
)

// prefijoToken distingue a simple vista un token de agente.
const prefijoToken = "agt_"

// tokenDeAgente adapta el store a lo que pide el middleware.
func (s *Server) tokenDeAgente(ctx context.Context, hash [32]byte) (*auth.Identidad, error) {
	t, err := s.store.TokenVigente(ctx, hash)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		s.log.Error("comprobar token de agente", "err", err)
		return nil, err
	}
	nombre := t.Name
	// Un token creado antes de reservar estos nombres no puede firmar como ellos.
	if store.NombreReservado(nombre) {
		nombre = "agente:" + nombre
	}
	return &auth.Identidad{Nombre: nombre, Sitios: t.Sites}, nil
}

func (s *Server) handleCreateToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name      string   `json:"name"`
		ExpiresAt string   `json:"expires_at"`
		Sites     []string `json:"sites"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	// Un campo mal escrito ("site") daría un token sin restricciones.
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request",
			"el cuerpo debe ser JSON con \"name\" y, opcionales, \"expires_at\" y \"sites\"")
		return
	}
	nuevo := store.NewToken{Name: req.Name, Sites: req.Sites}
	if req.ExpiresAt != "" {
		caduca, err := time.Parse(time.RFC3339, req.ExpiresAt)
		if err != nil || !caduca.After(time.Now()) {
			writeError(w, http.StatusBadRequest, "invalid_request",
				"expires_at debe ser una fecha futura en formato RFC3339")
			return
		}
		nuevo.ExpiresAt = &caduca
	}
	azar, err := generarSecreto()
	if err != nil {
		s.log.Error("generar token", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "no se pudo generar el token")
		return
	}
	// generarSecreto antepone "whsec_", que es de los secretos de webhook.
	token := prefijoToken + strings.TrimPrefix(azar, "whsec_")
	nuevo.Hash = sha256.Sum256([]byte(token))
	err = s.store.CreateTokenCon(r.Context(), nuevo)
	switch {
	case errors.Is(err, store.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
	case errors.Is(err, store.ErrTokenTaken):
		writeError(w, http.StatusConflict, "token_taken", err.Error())
	case err != nil:
		s.log.Error("crear token", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "no se pudo crear el token")
	default:
		s.auditar(r.Context(), "token.crear", req.Name, "caduca", req.ExpiresAt, "sitios", strings.Join(req.Sites, ","))
		marshalJSON(w, http.StatusCreated, map[string]string{"name": req.Name, "token": token})
	}
}

func (s *Server) handleListTokens(w http.ResponseWriter, r *http.Request) {
	tokens, err := s.store.ListTokens(r.Context())
	if err != nil {
		s.log.Error("listar tokens", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "no se pudieron listar los tokens")
		return
	}
	out := make([]map[string]any, 0, len(tokens))
	for _, t := range tokens {
		sitios := t.Sites
		if sitios == nil {
			sitios = []string{}
		}
		out = append(out, map[string]any{
			"name":       t.Name,
			"created_at": t.CreatedAt.Format(time.RFC3339),
			"revoked_at": fechaJSON(t.RevokedAt),
			"expires_at": fechaJSON(t.ExpiresAt),
			"sites":      sitios,
		})
	}
	marshalJSON(w, http.StatusOK, map[string]any{"tokens": out})
}

func (s *Server) handleRevokeToken(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	err := s.store.RevokeToken(r.Context(), name)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "token_not_found", "no hay un token activo con ese nombre")
		return
	}
	if err != nil {
		s.log.Error("revocar token", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "no se pudo revocar el token")
		return
	}
	s.auditar(r.Context(), "token.revocar", name)
	w.WriteHeader(http.StatusNoContent)
}

// handleRotarSecreto reemplaza el secreto del webhook; el anterior deja de valer.
func (s *Server) handleRotarSecreto(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	site, err := s.store.GetSite(r.Context(), slug)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "site_not_found", "no existe el sitio "+slug)
		return
	}
	if err != nil {
		s.log.Error("leer sitio", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "no se pudo leer el sitio")
		return
	}
	sec, err := generarSecreto()
	if err == nil {
		err = s.store.SetSecret(r.Context(), site.ID, "webhook", sec)
	}
	if err != nil {
		s.log.Error("rotar secreto", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "no se pudo cambiar el secreto")
		return
	}
	s.auditar(r.Context(), "secreto.rotar", site.Slug)
	marshalJSON(w, http.StatusOK, map[string]any{
		"webhook": map[string]string{
			"url":    s.cfg.BaseURL + "/api/v1/sites/" + site.Slug + "/webhook",
			"secret": sec,
			"nota":   "cópialo en Gitea ahora: no se vuelve a mostrar",
		},
	})
}

// fechaJSON devuelve la fecha en RFC3339, o null si no hay.
func fechaJSON(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.Format(time.RFC3339)
}
