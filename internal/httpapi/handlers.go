package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"agentsites/internal/auth"
	"agentsites/internal/deploy"
	"agentsites/internal/gitea"
	"agentsites/internal/store"
)

// handleHealthz responde sin autenticación. Además del estado del proceso,
// comprueba la base: un servicio que responde ok pero no puede escribir es peor
// que uno que cae, porque el orquestador no lo reinicia.
func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	if s.store != nil {
		if err := s.store.Ping(r.Context()); err != nil {
			marshalJSON(w, http.StatusServiceUnavailable, map[string]any{
				"status": "degraded",
				"error":  "base de datos inaccesible",
			})
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	estado := map[string]any{
		"status": "ok",
		"base":   s.cfg.BaseURL,
	}
	// Sigue siendo 200: reiniciar no lo arregla. No se nombran los sitios porque
	// esta ruta es pública; están en el log.
	if s.sinMarca > 0 {
		estado["warning"] = "hay sitios privados sin proteger: revisa el log del arranque"
	}
	marshalJSON(w, http.StatusOK, estado)
}

// --- sitios ---

// siteJSON es la representación pública de un sitio. No incluye el source_url
// completo (puede ser largo) ni ningún secreto.
type siteJSON struct {
	Slug         string `json:"slug"`
	URL          string `json:"url"`
	SourceType   string `json:"source_type"`
	SourceBranch string `json:"source_branch"`
	Subdir       string `json:"subdir"`
	MaxVersions  int    `json:"max_versions"`
	CreatedAt    string `json:"created_at"`
	// CurrentVersion es la versión publicada ahora mismo, o null si nunca se
	// publicó. Se lee del symlink, no de la base: la base puede tener una
	// versión registrada que la rotación ya borró del disco.
	CurrentVersion *int   `json:"current_version"`
	LastStatus     string `json:"last_status"`
	// Private indica que el sitio pide contraseña.
	Private bool `json:"private"`
}

func (s *Server) toJSON(site *store.Site) siteJSON {
	j := siteJSON{
		Slug:         site.Slug,
		URL:          s.cfg.BaseURL + "/" + site.Slug + "/",
		SourceType:   site.SourceType,
		SourceBranch: site.SourceBranch,
		Subdir:       site.Subdir,
		MaxVersions:  site.MaxVersions,
		CreatedAt:    site.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
	}
	if _, err := s.store.GetSecret(context.Background(), site.ID, deploy.ClaveDeSitio); err == nil {
		j.Private = true
	}
	if s.agentsites != nil {
		if v, err := s.agentsites.CurrentVersion(site.Slug); err == nil {
			j.CurrentVersion = &v
		}
	}
	return j
}

func (s *Server) handleListSites(w http.ResponseWriter, r *http.Request) {
	sites, err := s.store.ListSites(r.Context())
	if err != nil {
		s.log.Error("listar sitios", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "no se pudo listar los sitios")
		return
	}
	out := make([]siteJSON, 0, len(sites))
	for _, site := range sites {
		if !auth.PermiteSitio(r.Context(), site.Slug) {
			continue
		}
		j := s.toJSON(site)
		// El estado del último deploy: es lo que la UI muestra en la lista.
		if deps, err := s.store.ListDeployments(r.Context(), site.Slug); err == nil && len(deps) > 0 {
			j.LastStatus = deps[0].Status
		}
		out = append(out, j)
	}
	marshalJSON(w, http.StatusOK, map[string]any{"sites": out})
}

// createSiteRequest es el cuerpo de POST /api/v1/sites.
type createSiteRequest struct {
	Slug        string `json:"slug"`
	SourceType  string `json:"source_type"`
	SourceURL   string `json:"source_url"`
	Branch      string `json:"branch"`
	Subdir      string `json:"subdir"`
	MaxVersions int    `json:"max_versions"`
}

func (s *Server) handleCreateSite(w http.ResponseWriter, r *http.Request) {
	var req createSiteRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "cuerpo no es JSON válido")
		return
	}
	// Defaults. El subdir por defecto es "dist": es lo que produce un build de
	// Vite, Astro, SvelteKit y casi todo lo demás.
	if req.SourceType == "" {
		req.SourceType = "gitea"
	}
	if req.Branch == "" {
		req.Branch = "main"
	}
	if req.Subdir == "" {
		req.Subdir = "dist"
	}
	if req.MaxVersions == 0 {
		req.MaxVersions = 5
	}

	if !auth.PermiteSitio(r.Context(), req.Slug) {
		sitioNoPermitido(w)
		return
	}

	// La URL se valida ANTES de guardar, no al desplegar. Si se validara solo en
	// el deploy, un sitio con "file:///etc" se crearía sin error y fallaría
	// cuando alguien intentara publicarlo, y el fallo parecería de Gitea.
	if req.SourceType == "gitea" {
		if s.gitea != nil {
			if err := s.gitea.ValidateURL(req.SourceURL); err != nil {
				writeError(w, http.StatusBadRequest, "invalid_url", err.Error())
				return
			}
		} else if err := gitea.ValidateSourceURL(req.SourceURL); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_url", err.Error())
			return
		}
	}

	// Con source_type gitea el servicio clona con SU token y publica sin clave:
	// elegir el repo es cosa del administrador. Se comprueba después de validar
	// la URL y el subdir, para que un dato inválido dé 400 a cualquiera.
	if req.SourceType == "gitea" && !auth.EsAdmin(r.Context()) {
		if err := store.ValidateSubdir(req.Subdir); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		writeError(w, http.StatusForbidden, "forbidden",
			"crear sitios desde Gitea requiere el token de administrador; usa source_type \"upload\"")
		return
	}

	site, err := s.crearSitio(r.Context(), store.NewSiteParams{
		Slug: req.Slug, SourceType: req.SourceType, SourceURL: req.SourceURL,
		SourceBranch: req.Branch, Subdir: req.Subdir, MaxVersions: req.MaxVersions,
		CreatedBy: "api",
	})
	if err != nil {
		switch {
		case errors.Is(err, store.ErrSlugTaken):
			writeError(w, http.StatusConflict, "slug_taken", "ya existe un sitio con ese nombre")
		case errors.Is(err, store.ErrInvalid):
			writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		case errors.Is(err, gitea.ErrUnsafeURL):
			writeError(w, http.StatusBadRequest, "invalid_url", err.Error())
		default:
			s.log.Error("crear sitio", "err", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "no se pudo crear el sitio")
		}
		return
	}

	s.auditar(r.Context(), "sitio.crear", site.Slug, "fuente", site.SourceType)

	// El secreto del webhook se genera aquí y se devuelve UNA VEZ. Es lo que
	// permite que el cliente lo copie a Gitea sin abrir la base.
	sec, err := generarSecreto()
	if err != nil {
		s.log.Error("generar secreto", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "sitio creado pero no se pudo generar el secreto")
		return
	}
	if err := s.store.SetSecret(r.Context(), site.ID, "webhook", sec); err != nil {
		s.log.Error("guardar secreto", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "sitio creado pero no se pudo guardar el secreto")
		return
	}

	marshalJSON(w, http.StatusCreated, map[string]any{
		"site": s.toJSON(site),
		"webhook": map[string]string{
			"url":    s.cfg.BaseURL + "/api/v1/sites/" + site.Slug + "/webhook",
			"secret": sec,
			"nota":   "cópialo ahora: no se vuelve a mostrar",
		},
	})
}

func (s *Server) handleGetSite(w http.ResponseWriter, r *http.Request) {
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
	resp := map[string]any{"site": s.toJSON(site)}
	if s.agentsites != nil {
		if vs, err := s.store.ListVersions(r.Context(), site.ID); err == nil {
			out := make([]map[string]any, 0, len(vs))
			for _, v := range vs {
				existe := true
				if s.agentsites != nil {
					if _, err := s.agentsites.VersionDir(site.Slug, v.Version); err != nil {
						existe = false
					}
				}
				out = append(out, map[string]any{
					"version": v.Version, "size_bytes": v.SizeBytes,
					"commit_sha": v.CommitSHA, "created_at": v.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
					"en_disco": existe,
				})
			}
			resp["versions"] = out
		}
	}
	marshalJSON(w, http.StatusOK, resp)
}

// crearSitio aparta los restos privados de un nombre libre y da de alta el sitio,
// sin que otra operación pueda ponerle clave entre ambas cosas.
func (s *Server) crearSitio(ctx context.Context, p store.NewSiteParams) (*store.Site, error) {
	s.service.abrir.Lock()
	defer s.service.abrir.Unlock()
	_, err := s.store.GetSite(ctx, p.Slug)
	if errors.Is(err, store.ErrNotFound) {
		destino, err := s.agentsites.ApartarRestosPrivados(p.Slug)
		if err != nil {
			return nil, err
		}
		if destino != "" {
			s.log.Warn("había restos de un sitio privado; se apartaron", "slug", p.Slug, "en", destino)
		}
	} else if err != nil {
		return nil, err
	}
	return s.store.CreateSite(ctx, p)
}

func (s *Server) handleDeleteSite(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	// Con el candado de los deploys: borrar mientras uno publica se llevaría la
	// marca de privado y el deploy recrearía el sitio abierto.
	s.service.abrir.Lock()
	defer s.service.abrir.Unlock()
	site, err := s.store.GetSite(r.Context(), slug)
	var enCurso *store.Deployment
	if err == nil {
		enCurso, err = s.store.RunningDeploymentFor(r.Context(), site.ID)
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.log.Error("borrar sitio", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "no se pudo borrar el sitio")
		return
	}
	if enCurso != nil {
		marshalJSON(w, http.StatusConflict, map[string]any{
			"error": map[string]string{
				"code":    "deploy_running",
				"message": "hay un deploy en curso para este sitio; bórralo cuando termine",
			},
			"deployment_id": enCurso.ID,
		})
		return
	}
	// El directorio del sitio va primero o después de la base? Primero: si el
	// borrado de disco falla, el sitio sigue en la base y se puede reintentar. Si
	// se borrara la base primero y el disco fallara, quedarían archivos huérfanos
	// que nadie puede encontrar (el sitio ya no existe).
	if s.agentsites != nil {
		if err := s.agentsites.DeleteSite(slug); err != nil && !errors.Is(err, deploy.ErrNoSuchVersion) {
			if !strings.Contains(err.Error(), "no existe") {
				s.log.Warn("borrar directorio del sitio", "slug", slug, "err", err)
			}
		}
	}
	if err := s.store.DeleteSite(r.Context(), slug); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "site_not_found", "no existe el sitio "+slug)
			return
		}
		s.log.Error("borrar sitio", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "no se pudo borrar el sitio")
		return
	}
	s.auditar(r.Context(), "sitio.borrar", slug)
	w.WriteHeader(http.StatusNoContent)
}

// --- deploy ---

func (s *Server) handleDeploy(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	if s.service == nil {
		writeError(w, http.StatusServiceUnavailable, "no_gitea", "el servicio no tiene cliente de Gitea configurado")
		return
	}
	kick, err := s.service.KickoffDeploy(r.Context(), slug, "api")
	if errors.Is(err, ErrDeployRunning) {
		// 409 con el id del que corre: el cliente puede consultarlo en vez de
		// quedarse sin saber qué está pasando.
		w.Header().Set("Location", fmt.Sprintf("/api/v1/deployments/%d", kick.DeploymentID))
		marshalJSON(w, http.StatusConflict, map[string]any{
			"error": map[string]string{
				"code":    "deploy_running",
				"message": "ya hay un deploy en curso para este sitio",
			},
			"deployment_id": kick.DeploymentID,
		})
		return
	}
	if errors.Is(err, ErrSiteNotFound) {
		writeError(w, http.StatusNotFound, "site_not_found", "no existe el sitio "+slug)
		return
	}
	if errors.Is(err, ErrNoGitea) {
		writeError(w, http.StatusBadRequest, "not_gitea_site", err.Error())
		return
	}
	if err != nil {
		s.log.Error("desplegar", "slug", slug, "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "no se pudo iniciar el deploy")
		return
	}

	s.auditar(r.Context(), "sitio.desplegar", slug, "deploy", kick.DeploymentID)

	// 202: el deploy corre en segundo plano. Location apunta al recurso que
	// permite seguirlo.
	w.Header().Set("Location", fmt.Sprintf("/api/v1/deployments/%d", kick.DeploymentID))
	marshalJSON(w, http.StatusAccepted, map[string]any{
		"deployment_id": kick.DeploymentID,
		"status":        kick.Status,
		"poll":          fmt.Sprintf("/api/v1/deployments/%d", kick.DeploymentID),
	})
}

// deploymentJSON es la representación de un deploy. El commit_url permite que la
// UI muestre el enlace sin tener que construirlo.
type deploymentJSON struct {
	ID         int64  `json:"id"`
	Slug       string `json:"slug"`
	Status     string `json:"status"`
	Trigger    string `json:"trigger"`
	CommitSHA  string `json:"commit_sha"`
	CommitURL  string `json:"commit_url"`
	Version    *int   `json:"version"`
	SizeBytes  *int64 `json:"size_bytes"`
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at"`
	DurationMS *int64 `json:"duration_ms"`
	Error      string `json:"error"`
	Actor      string `json:"actor"`
}

func (s *Server) toDeploymentJSON(d *store.Deployment) deploymentJSON {
	j := deploymentJSON{
		ID: d.ID, Slug: d.Slug, Status: d.Status, Trigger: d.Trigger,
		Version: d.Version, SizeBytes: d.SizeBytes, DurationMS: d.DurationMS,
		Actor: d.Actor,
	}
	if d.CommitSHA != nil {
		j.CommitSHA = *d.CommitSHA
		if s.gitea != nil {
			j.CommitURL = s.gitea.CommitURL(*d.CommitSHA)
		}
	}
	if d.FinishedAt != nil {
		j.FinishedAt = d.FinishedAt.Format("2006-01-02T15:04:05Z07:00")
	}
	j.StartedAt = d.StartedAt.Format("2006-01-02T15:04:05Z07:00")
	if d.Error != nil {
		j.Error = *d.Error
	}
	return j
}

func (s *Server) handleGetDeployment(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_id", err.Error())
		return
	}
	d, err := s.store.GetDeployment(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "deployment_not_found", fmt.Sprintf("no existe el deploy %d", id))
		return
	}
	if err != nil {
		s.log.Error("leer deploy", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "no se pudo leer el deploy")
		return
	}
	if !auth.PermiteSitio(r.Context(), d.Slug) {
		sitioNoPermitido(w)
		return
	}
	marshalJSON(w, http.StatusOK, map[string]any{"deployment": s.toDeploymentJSON(d)})
}

func (s *Server) handleListDeployments(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	deps, err := s.store.ListDeployments(r.Context(), slug)
	if err != nil {
		s.log.Error("listar deploys", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "no se pudo listar el historial")
		return
	}
	out := make([]deploymentJSON, 0, len(deps))
	for _, d := range deps {
		out = append(out, s.toDeploymentJSON(d))
	}
	marshalJSON(w, http.StatusOK, map[string]any{"deployments": out})
}

// handleDeploymentLogs devuelve los eventos como texto plano, no JSON.
//
// Razón: en la imagen final (scratch) no hay cat, ni less, ni shell. Un `docker
// exec` no puede leer el log de un deploy. Con text/plain, `curl .../logs` lo
// muestra directamente, y una CLI puede imprimirlo sin parsear JSON.
func (s *Server) handleDeploymentLogs(w http.ResponseWriter, r *http.Request) {
	id, err := parseID(r, "id")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_id", err.Error())
		return
	}
	d, err := s.store.GetDeployment(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "deployment_not_found", fmt.Sprintf("no existe el deploy %d", id))
		return
	}
	if err != nil {
		s.log.Error("leer deploy", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "no se pudo leer el deploy")
		return
	}
	if !auth.PermiteSitio(r.Context(), d.Slug) {
		sitioNoPermitido(w)
		return
	}
	evs, err := s.store.ListEvents(r.Context(), id)
	if err != nil {
		s.log.Error("leer eventos", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "no se pudo leer el log")
		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	// El log se está escribiendo: no tiene sentido cachearlo.
	w.Header().Set("X-Content-Type-Options", "nosniff")

	var b strings.Builder
	fmt.Fprintf(&b, "deploy %d  sitio %s  estado %s  disparo %s\n", d.ID, d.Slug, d.Status, d.Trigger)
	if d.Actor != "" {
		fmt.Fprintf(&b, "pedido por %s\n", d.Actor)
	}
	if d.CommitSHA != nil {
		fmt.Fprintf(&b, "commit %s\n", *d.CommitSHA)
	}
	fmt.Fprintf(&b, "----\n")
	if len(evs) == 0 {
		b.WriteString("(sin eventos)\n")
	}
	for _, e := range evs {
		fmt.Fprintf(&b, "%s  %-5s  %s\n", e.At.Format("15:04:05"), e.Level, e.Message)
	}
	if d.Error != nil {
		fmt.Fprintf(&b, "----\nerror: %s\n", *d.Error)
	}
	w.Write([]byte(b.String()))
}

func (s *Server) handleRollback(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	var req struct {
		Version int `json:"version"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "cuerpo no es JSON válido")
		return
	}
	if req.Version <= 0 {
		writeError(w, http.StatusBadRequest, "invalid_version", "version debe ser un número positivo")
		return
	}
	err := s.service.Rollback(r.Context(), slug, req.Version)
	switch {
	case errors.Is(err, ErrSiteNotFound):
		writeError(w, http.StatusNotFound, "site_not_found", "no existe el sitio "+slug)
	case errors.Is(err, deploy.ErrNoSuchVersion):
		writeError(w, http.StatusNotFound, "version_not_found", err.Error())
	case errors.Is(err, ErrDeployRunning):
		writeError(w, http.StatusConflict, "deploy_running", "hay un deploy en curso para este sitio")
	case err != nil:
		s.log.Error("rollback", "slug", slug, "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "no se pudo hacer rollback")
	default:
		s.auditar(r.Context(), "sitio.rollback", slug, "version", req.Version)
		v := req.Version
		marshalJSON(w, http.StatusOK, map[string]any{
			"site":            map[string]string{"slug": slug},
			"current_version": v,
		})
	}
}

// handleListVersions devuelve las versiones en disco con su estado.
func (s *Server) handleListVersions(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	site, err := s.store.GetSite(r.Context(), slug)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "site_not_found", "no existe el sitio "+slug)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "no se pudo leer el sitio")
		return
	}
	vs, err := s.store.ListVersions(r.Context(), site.ID)
	if err != nil {
		s.log.Error("listar versiones", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "no se pudo listar las versiones")
		return
	}
	current, _ := s.agentsites.CurrentVersion(slug)
	out := make([]map[string]any, 0, len(vs))
	for _, v := range vs {
		_, errDisco := s.agentsites.VersionDir(slug, v.Version)
		out = append(out, map[string]any{
			"version":    v.Version,
			"size_bytes": v.SizeBytes,
			"commit_sha": v.CommitSHA,
			"created_at": v.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
			"en_disco":   errDisco == nil,
			"es_actual":  v.Version == current,
		})
	}
	marshalJSON(w, http.StatusOK, map[string]any{"versions": out, "current": current})
}
