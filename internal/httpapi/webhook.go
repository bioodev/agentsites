package httpapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"agentsites/internal/gitea"
	"agentsites/internal/store"
)

func rechazarFirma(w http.ResponseWriter) {
	writeError(w, http.StatusUnauthorized, "bad_signature", "firma inválida")
}

// handleWebhook recibe los webhooks de Gitea.
//
// Ruta de autenticación: NO usa el Bearer token. Cada sitio tiene su propio
// secreto, y la prueba es que el firmante conocía ese secreto. Por eso el
// middleware de auth deja pasar este path (ver internal/auth).
//
// Respuestas, y por qué cada una:
//   - 200 + "ignorado": el evento no es un push, o el push no corresponde a este
//     sitio. Gitea marca un hook como fallido si responde 4xx, y lo desactiva
//     tras varios fallos. Un webhook de "all events" manda issues, stars, forks…
//     y todos deben responderse 200.
//   - 202: el deploy se lanzó.
//   - 401: la firma no cuadra. Gitea registra el fallo en el historial del hook,
//     que es donde se mira para diagnosticar.
//   - 400: el cuerpo no es un push válido.
func (s *Server) handleWebhook(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")

	// 1. Leer el cuerpo con tope. El cuerpo va firmado: hay que leer los bytes
	//    EXACTOS, y un LimitReader evita que alguien mande un cuerpo enorme para
	//    agotar memoria (aunque la firma fuera a fallar igualmente).
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.cfg.WebhookMaxBody))
	if err != nil {
		s.log.Warn("cuerpo de webhook ilegible", "slug", slug, "err", err)
		writeError(w, http.StatusBadRequest, "body_too_large",
			"el cuerpo del webhook supera el límite o no se puede leer")
		return
	}

	site, err := s.store.GetSite(r.Context(), slug)
	// Sitio inexistente, sin secreto o firma mala responden igual: si no, el
	// código de estado serviría para enumerar sitios sin credenciales.
	if errors.Is(err, store.ErrNotFound) {
		// Se calcula igual una firma, para que el tiempo no delate el sitio.
		_ = gitea.VerifyWebhookSignature("relleno", r.Header.Get("X-Gitea-Signature"), body)
		rechazarFirma(w)
		return
	}
	if err != nil {
		s.log.Error("leer sitio del webhook", "slug", slug, "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "no se pudo leer el sitio")
		return
	}

	// 2. Verificar la firma. Antes de mirar NADA del cuerpo.
	secret, err := s.store.GetSecret(r.Context(), site.ID, "webhook")
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.log.Error("leer secreto del webhook", "slug", slug, "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "no se pudo leer el sitio")
		return
	}
	if err != nil {
		// Sin secreto no se puede validar nada. 401, no 200: si se aceptara sin
		// secreto, cualquiera podría desplegar el sitio.
		s.log.Warn("sitio sin secreto de webhook", "slug", slug)
		rechazarFirma(w)
		return
	}
	if err := gitea.VerifyWebhookSignature(secret, r.Header.Get("X-Gitea-Signature"), body); err != nil {
		s.log.Warn("firma de webhook inválida", "slug", slug, "err", err)
		rechazarFirma(w)
		return
	}

	// 3. ¿Es un push? Cualquier otro evento: 200 e ignorado.
	evento := r.Header.Get("X-Gitea-Event")
	if evento != "push" {
		w.Header().Set("X-AgentSites-Ignored", evento)
		w.WriteHeader(http.StatusOK)
		return
	}

	// 4. Parsear y decidir.
	payload, err := gitea.ParsePush(body)
	if err != nil {
		s.log.Warn("payload de webhook inválido", "slug", slug, "err", err)
		writeError(w, http.StatusBadRequest, "invalid_payload", "el payload no es un push válido")
		return
	}

	// El repo del sitio se deriva de su source_url: owner/repo.
	repoSlug := gitea.RepoSlug(site.SourceURL)
	if repoSlug == "" {
		// Un sitio de upload no tiene webhook: no hay de dónde llegó el push.
		w.WriteHeader(http.StatusOK)
		return
	}
	if ok, razon := gitea.ShouldDeploy(*payload, repoSlug, site.SourceBranch); !ok {
		// Push que no aplica a este sitio. 200 con la razón en una cabecera: Gitea
		// no lo marca como fallido y quien mira el log del servicio ve por qué.
		w.Header().Set("X-AgentSites-Ignored", sanitizarHeader(razon))
		w.WriteHeader(http.StatusOK)
		return
	}

	// 5. Defensa contra replay. La firma HMAC prueba que alguien con el secreto
	//    firmó esos bytes, pero NO que sean recientes: un payload capturado se
	//    puede reenviar para siempre. Si el 'after' es el mismo que el del último
	//    deploy, no hay nada nuevo que publicar.
	if ultimo := s.ultimoCommit(r.Context(), slug); ultimo != nil && *ultimo == payload.After {
		w.Header().Set("X-AgentSites-Ignored", "el commit ya era el del último deploy")
		w.WriteHeader(http.StatusOK)
		return
	}

	// 6. Lanzar el deploy.
	kick, err := s.service.KickoffDeploy(r.Context(), slug, "webhook")
	if errors.Is(err, ErrDeployRunning) {
		// Un deploy ya corre. 202 con el id del que corre: el push se acepta
		// (Gitea no debe reintentarlo) y quien lo vigila mira ese deploy. El riesgo
		// es que este push se pierda; se acepta porque encadenar deploys atrás
		// crearía una cola que un push rápido llenaría.
		w.Header().Set("Location", "/api/v1/deployments/"+strconv.FormatInt(kick.DeploymentID, 10))
		marshalJSON(w, http.StatusAccepted, map[string]any{
			"status":        "running",
			"deployment_id": kick.DeploymentID,
			"nota":          "ya había un deploy en curso; este push no se encoló",
		})
		return
	}
	if err != nil {
		switch {
		case errors.Is(err, ErrNoGitea):
			// El servicio no puede desplegar: 503, y el texto lo dice. Un 500
			// genérico haría pensar a Gitea que es un fallo del servidor y que
			// debe reintentar, cuando no se arregla reintentando.
			writeError(w, http.StatusServiceUnavailable, "no_gitea", err.Error())
		case errors.Is(err, ErrSiteNotFound):
			writeError(w, http.StatusNotFound, "site_not_found", "no existe el sitio "+slug)
		default:
			s.log.Error("webhook: no se pudo lanzar el deploy", "slug", slug, "err", err)
			// 500 para que Gitea reintente: el deploy no llegó a existir.
			writeError(w, http.StatusInternalServerError, "internal_error", "no se pudo lanzar el deploy")
		}
		return
	}

	s.log.Info("auditoría", "accion", "sitio.desplegar", "actor", "webhook", "objetivo", slug, "deploy", kick.DeploymentID)

	w.Header().Set("Location", "/api/v1/deployments/"+strconv.FormatInt(kick.DeploymentID, 10))
	marshalJSON(w, http.StatusAccepted, map[string]any{
		"status":        "queued",
		"deployment_id": kick.DeploymentID,
		"commit":        payload.After,
	})
}

// ultimoCommit devuelve el commit_sha del último deploy exitoso del sitio, o nil.
// Es la base de la defensa contra replay.
func (s *Server) ultimoCommit(ctx context.Context, slug string) *string {
	deps, err := s.store.ListDeployments(ctx, slug)
	if err != nil {
		return nil
	}
	for _, d := range deps {
		if d.Status == "success" && d.CommitSHA != nil {
			return d.CommitSHA
		}
	}
	return nil
}

// sanitizarHeader deja un valor apto para una cabecera HTTP: sin CR ni LF, que
// romperían la respuesta, y recortado.
func sanitizarHeader(s string) string {
	s = strings.NewReplacer("\r", " ", "\n", " ", "\x00", " ").Replace(s)
	if len(s) > 120 {
		s = s[:120]
	}
	return s
}
