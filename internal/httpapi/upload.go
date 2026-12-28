package httpapi

import (
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"

	"agentsites/internal/deploy"
	"agentsites/internal/store"
)

// handleUpload recibe un zip multipart (campo `file`) y lo publica como versión
// nueva del sitio.
//
// A diferencia de POST /deploy, que es asíncrono (202 + poll), aquí el cliente
// ya está enviando el cuerpo: la respuesta llega cuando el sitio está publicado,
// con la versión creada. El trabajo pesado (extraer y validar) es idéntico al
// del flujo de Gitea; lo único propio es que el origen es un zip no confiable.
func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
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

	// El cuerpo entero se acota ANTES de leer nada. Sin esto, un cliente podría
	// enviar gigabytes y llenar el disco antes de que ninguna otra comprobación
	// se ejecute. MaxBytesReader corta la lectura al pasarse.
	if s.cfg.MaxUploadBytes > 0 {
		r.Body = http.MaxBytesReader(w, r.Body, s.cfg.MaxUploadBytes)
	}

	mr, err := r.MultipartReader()
	if err != nil {
		if esCuerpoDemasiadoGrande(err) {
			writeError(w, http.StatusRequestEntityTooLarge, "upload_too_large", "el zip supera el límite de subida")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_multipart", "el cuerpo debe ser multipart/form-data")
		return
	}

	parte, err := parteArchivo(mr)
	if errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "missing_file", "falta el campo `file` con el zip")
		return
	}
	if err != nil {
		if esCuerpoDemasiadoGrande(err) {
			writeError(w, http.StatusRequestEntityTooLarge, "upload_too_large", "el zip supera el límite de subida")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_multipart", "no se pudo leer el zip")
		return
	}
	defer parte.Close()

	res, err := s.service.PublishUpload(r.Context(), site, parte)
	s.auditar(r.Context(), "sitio.subir", slug, "deploy", res.DeploymentID, "ok", err == nil)
	if err != nil {
		s.escribirErrorSubida(w, slug, res.DeploymentID, err)
		return
	}

	marshalJSON(w, http.StatusCreated, map[string]any{
		"site":          map[string]string{"slug": slug},
		"version":       res.Version,
		"size_bytes":    res.SizeBytes,
		"file_count":    res.FileCount,
		"deployment_id": res.DeploymentID,
		// Lo que no se publicó y lo que conviene revisar; vacíos, nunca null.
		"omitted":  append([]string{}, res.Omitidos...),
		"warnings": append([]string{}, res.Avisos...),
	})
}

// parteArchivo devuelve la primera parte multipart llamada "file". Devuelve
// io.EOF si el formulario no la trae.
func parteArchivo(mr *multipart.Reader) (*multipart.Part, error) {
	for {
		p, err := mr.NextPart()
		if err != nil {
			return nil, err
		}
		if p.FormName() == "file" {
			return p, nil
		}
		p.Close()
	}
}

// esCuerpoDemasiadoGrande reconoce el corte de http.MaxBytesReader. Se mira el
// tipo y, como red de seguridad, el texto de mime/multipart, que en algunas
// versiones envuelve el error en vez de propagarlo tal cual.
func esCuerpoDemasiadoGrande(err error) bool {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return true
	}
	return err != nil && strings.Contains(err.Error(), "request body too large")
}

// escribirErrorSubida traduce los errores tipados de la subida a la forma de
// error de la API. Cada caso tiene su código porque un cliente distingue "el zip
// es peligroso" (400) de "el zip es demasiado grande" (413) de "ya hay un deploy
// corriendo" (409).
func (s *Server) escribirErrorSubida(w http.ResponseWriter, slug string, deploymentID int64, err error) {
	switch {
	case errors.Is(err, ErrDeployRunning):
		if deploymentID > 0 {
			w.Header().Set("Location", fmt.Sprintf("/api/v1/deployments/%d", deploymentID))
		}
		marshalJSON(w, http.StatusConflict, map[string]any{
			"error": map[string]string{
				"code":    "deploy_running",
				"message": "ya hay un deploy en curso para este sitio",
			},
			"deployment_id": deploymentID,
		})
	case esCuerpoDemasiadoGrande(err):
		writeError(w, http.StatusRequestEntityTooLarge, "upload_too_large", "el zip supera el límite de subida")
	case errors.Is(err, deploy.ErrUnsafeZip):
		writeError(w, http.StatusBadRequest, "unsafe_zip", err.Error())
	case errors.Is(err, deploy.ErrNotZip):
		writeError(w, http.StatusBadRequest, "invalid_zip", err.Error())
	case errors.Is(err, deploy.ErrNoIndex):
		writeError(w, http.StatusBadRequest, "no_index", err.Error())
	case errors.Is(err, deploy.ErrUploadTooLarge),
		errors.Is(err, deploy.ErrFileTooLarge),
		errors.Is(err, deploy.ErrTooLarge):
		// 413: la petición es válida, pero su contenido no cabe en la cuota.
		writeError(w, http.StatusRequestEntityTooLarge, "upload_too_large", err.Error())
	case errors.Is(err, deploy.ErrUnsafeSlug):
		writeError(w, http.StatusBadRequest, "invalid_slug", err.Error())
	default:
		s.log.Error("subida de zip", "slug", slug, "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "no se pudo publicar la subida")
	}
}
