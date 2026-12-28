package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"agentsites/internal/auth"
	"agentsites/internal/config"
	"agentsites/internal/deploy"
	"agentsites/internal/gitea"
	"agentsites/internal/store"
)

// Server agrupa lo que los handlers necesitan. Los tests construyen uno con New
// sobre un directorio temporal, así que nada aquí toca rutas reales.
type Server struct {
	cfg        *config.Config
	log        *slog.Logger
	store      *store.Store
	agentsites *deploy.AgentSites
	gitea      *gitea.Client
	service    *Service
	limite     *auth.Limite
	claves     *auth.ClavesSitios
	// sinMarca cuenta los sitios privados que no se pudieron marcar al arrancar.
	sinMarca int

	// purgaCancel y purgaDone los fija IniciarPurga; Close los usa para parar la
	// purga y esperarla. Nil si nunca se llamó a IniciarPurga.
	purgaCancel context.CancelFunc
	purgaDone   chan struct{}
}

// New construye el Server. Fallar aquí (config inválida, base no abierta) es mejor
// que arrancar un proceso que responde /healthz y falla en cada deploy.
//
// El cliente de Gitea es opcional: sin token, el servicio sirve sitios de tipo
// "upload" y rechaza los de Gitea con un mensaje claro, en vez de no arrancar.
func New(cfg *config.Config, log *slog.Logger) (*Server, error) {
	if cfg == nil {
		return nil, errConfigNil
	}
	if log == nil {
		log = slog.Default()
	}
	excluir, err := deploy.ListaExclusion(cfg.Deny)
	if err != nil {
		return nil, fmt.Errorf("AGENTSITES_DENY: %w", err)
	}
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	// Un reinicio deja deploys en 'running' que bloquearían el sitio para siempre.
	if n, err := st.CancelRunning(context.Background()); err != nil {
		st.Close()
		return nil, err
	} else if n > 0 {
		log.Warn("deploys huérfanos cancelados", "cantidad", n)
	}
	s := &Server{
		cfg:    cfg,
		limite: auth.NuevoLimite(10, time.Minute, time.Now),
		claves: auth.NuevasClavesSitios(time.Now),
		log:    log,
		store:  st,
		agentsites: deploy.New(st, cfg.SitesDir, deploy.Limits{
			MaxSiteBytes: cfg.MaxSiteBytes,
			MaxFileBytes: cfg.MaxFileBytes,
		}),
	}
	s.agentsites.Excluir = excluir
	if cfg.GiteaToken != "" {
		g, err := gitea.New(gitea.ClientOptions{
			Token:  cfg.GiteaToken,
			User:   cfg.GiteaUser,
			WebURL: cfg.GiteaWebURL,
		})
		if err != nil {
			st.Close()
			return nil, fmt.Errorf("cliente de Gitea: %w", err)
		}
		s.gitea = g
	} else {
		log.Warn("sin AGENTSITES_GITEA_TOKEN: los sitios de Gitea no se podrán desplegar")
	}
	s.service = NewService(st, s.agentsites, s.gitea, log, cfg.BaseURL, cfg.MaxUploadBytes)
	// El clon incluye .git y lo que queda fuera de subdir: necesita holgura.
	s.service.maxClon = 2 * cfg.MaxSiteBytes
	s.agentsites.LimpiarTemporales()
	if err := s.reponerMarcas(context.Background()); err != nil {
		st.Close()
		return nil, err
	}
	return s, nil
}

// Close cierra la base. Lo llama main al terminar.
//
// El orden importa: primero la purga y Stop (cancelan y ESPERAN a que terminen),
// después la base. Cerrarla antes dejaría escrituras contra una base cerrada.
func (s *Server) Close() error {
	if s.purgaCancel != nil {
		s.purgaCancel()
		<-s.purgaDone
	}
	if s.service != nil {
		s.service.Stop(10 * time.Second)
	}
	if s.store != nil {
		return s.store.Close()
	}
	return nil
}

// Handler devuelve el mux con todo lo registrado, ya envuelto en el middleware de
// autenticación.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// /healthz va sin autenticación a propósito: lo consultan el healthcheck de
	// Docker, el orquestador y un monitor.
	mux.HandleFunc("GET /healthz", s.handleHealthz)

	// Raíz: texto plano con el nombre del servicio, para un `curl` de diagnóstico.
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write([]byte("agentsites\n"))
	})

	// Sitios.
	mux.HandleFunc("GET /api/v1/sites", s.handleListSites)
	mux.HandleFunc("POST /api/v1/sites", s.handleCreateSite)
	mux.HandleFunc("GET /api/v1/sites/{slug}", porSitio(s.handleGetSite))
	mux.HandleFunc("DELETE /api/v1/sites/{slug}", auth.SoloAdmin(s.handleDeleteSite))
	mux.HandleFunc("POST /api/v1/sites/{slug}/webhook-secret", auth.SoloAdmin(s.handleRotarSecreto))

	// Sitios privados. La consulta de Caddy no lleva token: ver auth.
	mux.HandleFunc("PUT /api/v1/sites/{slug}/password", auth.SoloAdmin(s.handlePonerClave))
	mux.HandleFunc("DELETE /api/v1/sites/{slug}/password", auth.SoloAdmin(s.handleQuitarClave))
	mux.HandleFunc("GET /_acceso/{slug}", s.handleAcceso)

	// Tokens de agente.
	mux.HandleFunc("POST /api/v1/tokens", auth.SoloAdmin(s.handleCreateToken))
	mux.HandleFunc("GET /api/v1/tokens", auth.SoloAdmin(s.handleListTokens))
	mux.HandleFunc("DELETE /api/v1/tokens/{name}", auth.SoloAdmin(s.handleRevokeToken))

	// Deploy.
	mux.HandleFunc("POST /api/v1/sites/{slug}/deploy", porSitio(s.handleDeploy))
	mux.HandleFunc("POST /api/v1/sites/{slug}/upload", porSitio(s.handleUpload))
	mux.HandleFunc("GET /api/v1/sites/{slug}/deployments", porSitio(s.handleListDeployments))
	mux.HandleFunc("POST /api/v1/sites/{slug}/rollback", porSitio(s.handleRollback))
	mux.HandleFunc("GET /api/v1/sites/{slug}/versions", porSitio(s.handleListVersions))

	// Un deploy concreto y su log.
	mux.HandleFunc("GET /api/v1/deployments/{id}", s.handleGetDeployment)
	mux.HandleFunc("GET /api/v1/deployments/{id}/logs", s.handleDeploymentLogs)

	// Webhook de Gitea. Se autentica con HMAC del cuerpo, no con el token, y por
	// eso el middleware de auth deja pasar este path. El handler verifica la
	// firma antes de mirar nada del contenido.
	mux.HandleFunc("POST /api/v1/sites/{slug}/webhook", s.handleWebhook)

	// Documentación: solo si se activa con AGENTSITES_DOCS; apagada, las rutas
	// responden 404. Todo sale del binario, sin CDN.
	if s.cfg.DocsEnabled {
		mux.HandleFunc("GET /openapi.yaml", s.handleOpenAPI)
		mux.HandleFunc("GET /docs", s.handleDocs)
		mux.HandleFunc("GET /docs/static/{file}", s.handleDocsStatic)
	}

	// Todo lo demás va detrás del token. El middleware deja pasar /healthz, / y
	// los .../webhook (que llevan HMAC propio, Task 7).
	return auth.Proteger(auth.Opciones{
		Admin:  s.cfg.APIToken,
		Agente: s.tokenDeAgente,
		Limite: s.limite,
	}, withRecover(s.log, mux))
}

// errorBody es la forma única de error de la API. Un cliente (el MCP incluido)
// solo tiene que mirar error.code.
type errorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	var b errorBody
	b.Error.Code = code
	b.Error.Message = msg
	_ = json.NewEncoder(w).Encode(b)
}
