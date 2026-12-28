package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentsites/internal/auth"
	"agentsites/internal/deploy"
	"agentsites/internal/gitea"
	"agentsites/internal/store"
)

// Service orquesta un deploy de principio a fin. Vive aparte de los handlers
// para que el flujo se pueda probar sin HTTP y para que el MCP (fase 2) pueda
// reutilizarlo sin duplicar la lógica.
type Service struct {
	store   *store.Store
	deploy  *deploy.AgentSites
	gitea   *gitea.Client
	log     *slog.Logger
	baseURL string

	// maxUpload es el tope del zip que acepta una subida (comprimido). Viene de
	// la config; el deploy en sí lo vuelve a comprobar al medir lo extraído.
	maxUpload int64

	// maxConcurreny es cuántos deploys pueden correr a la vez en el proceso. Por
	// defecto 2: un clon de git y una extracción de 200 MB saturan el disco, y
	// más simultáneos solo hacen que todos tarden más.
	sem chan struct{}

	// maxClon acota en bytes lo que un clon puede ocupar; 0 = sin tope.
	maxClon int64

	// abrir hace que comprobar si hay un deploy y abrir otro sea un solo paso.
	abrir sync.Mutex

	// registros guarda en memoria los deploys en curso, para poder cancelarlos
	// al apagar. La fuente de verdad es la base (status='running'), esto solo
	// guarda el cancel.
	cancels sync.Map // deploymentID -> context.CancelFunc
	// wg cuenta los deploys en curso para que Stop pueda ESPERAR a que
	// terminen antes de cerrar la base.
	wg sync.WaitGroup
}

func NewService(st *store.Store, dep *deploy.AgentSites, g *gitea.Client, log *slog.Logger, baseURL string, maxUpload int64) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{
		store: st, deploy: dep, gitea: g, log: log, baseURL: strings.TrimRight(baseURL, "/"),
		maxUpload: maxUpload,
		sem:       make(chan struct{}, 2),
	}
}

// Errores que el handler traduce a HTTP. Cada uno con su código: un cliente tiene
// que poder distinguir "no existe" de "ya hay un deploy corriendo" de "falló".
var (
	ErrSiteNotFound  = errors.New("sitio no encontrado")
	ErrDeployRunning = errors.New("ya hay un deploy en curso")
	ErrNoGitea       = errors.New("este sitio no se despliega desde Gitea")
)

// Resultado del disparo de un deploy.
type DeployKickoff struct {
	DeploymentID int64
	Status       string
}

// UploadResult es lo publicado por una subida más el id del deploy que la
// registró, para que el cliente pueda consultar su log.
type UploadResult struct {
	deploy.PublishResult
	DeploymentID int64
}

// PublishUpload publica un zip subido de forma SÍNCRONA. El cliente ya está
// enviando el cuerpo, así que no tiene sentido un 202 con poll: la extracción
// dura lo que dura y la respuesta trae el resultado.
//
// Aun así se abre un deploy (trigger 'upload') y se marca running/success/failed,
// para que el historial y los logs sean los mismos que en el flujo de Gitea.
func (s *Service) PublishUpload(ctx context.Context, site *store.Site, zip io.Reader) (UploadResult, error) {
	var out UploadResult

	// Un deploy en curso bloquea la subida, igual que bloquea a otro deploy: dos
	// publicaciones a la vez competirían por el mismo número de versión y por el
	// symlink current.
	abierto := false
	s.abrir.Lock()
	defer func() {
		if !abierto {
			s.abrir.Unlock()
		}
	}()
	if running, err := s.store.RunningDeploymentFor(ctx, site.ID); err != nil {
		return out, err
	} else if running != nil {
		out.DeploymentID = running.ID
		return out, fmt.Errorf("%w: deploy %d", ErrDeployRunning, running.ID)
	}

	dep, err := s.store.StartDeployment(ctx, store.StartParams{
		SiteID: site.ID, Slug: site.Slug, Trigger: "upload", Actor: auth.Actor(ctx),
	})
	if err != nil {
		return out, err
	}
	abierto = true
	s.abrir.Unlock()
	out.DeploymentID = dep.ID

	ev := func(level, msg string) {
		if err := s.store.AddEvent(context.WithoutCancel(ctx), dep.ID, site.ID, site.Slug, level, msg); err != nil {
			s.log.Error("no se pudo registrar el evento", "deployment", dep.ID, "err", err)
		}
	}
	ev("info", "subida de zip: extrayendo y validando")

	res, err := s.deploy.PublishZip(ctx, deploy.PublishZipOptions{
		Slug: site.Slug, SiteID: site.ID, Source: zip,
		MaxUpload: s.maxUpload, MaxVersions: site.MaxVersions,
	})
	if err != nil {
		ev("error", "fallo al publicar la subida: "+err.Error())
		s.finishDeploy(ctx, dep, site, "failed", err.Error(), nil)
		return out, err
	}

	registrarFiltro(ev, res)
	ev("info", fmt.Sprintf("publicado v%d (%s, %d archivos)", res.Version, humanSize(res.SizeBytes), res.FileCount))
	if err := s.store.FinishDeployment(context.WithoutCancel(ctx), store.FinishParams{
		DeploymentID: dep.ID, Status: "success",
		Version: &res.Version, SizeBytes: &res.SizeBytes,
	}); err != nil {
		s.log.Error("no se pudo cerrar el deploy", "deployment", dep.ID, "err", err)
	}
	out.PublishResult = res
	return out, nil
}

// KickoffDeploy abre un deploy y lo lanza en segundo plano. Devuelve enseguida
// con el id: el cliente hace poll a GET /deployments/{id}.
//
// El 409 por deploy ya en curso se comprueba ANTES de abrir el nuevo, y se
// devuelve con el id del que está corriendo para que el cliente pueda observarlo
// en vez de quedarse sin saber qué pasó.
func (s *Service) KickoffDeploy(ctx context.Context, slug, trigger string) (*DeployKickoff, error) {
	site, err := s.store.GetSite(ctx, slug)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("%w: %s", ErrSiteNotFound, slug)
	}
	if err != nil {
		return nil, err
	}
	if site.SourceType != "gitea" {
		return nil, fmt.Errorf("%w: %s es de tipo %s", ErrNoGitea, slug, site.SourceType)
	}
	// Sin cliente de Gitea no se puede desplegar. Se comprueba ANTES de abrir el
	// deploy: si se comprobara después, el cliente recibiría un 202 y luego el
	// deploy fallaría, cuando el error era preventable y hay que decirlo ya.
	if s.gitea == nil {
		return nil, fmt.Errorf("%w: el servicio no tiene AGENTSITES_GITEA_TOKEN configurado", ErrNoGitea)
	}
	// La URL se valida otra vez aquí, no solo al crear el sitio. El store acepta
	// cualquier https, y entre el alta y el deploy algo podría haber cambiado
	// el source_url en la base (un restore, una edición manual).
	if err := s.gitea.ValidateURL(site.SourceURL); err != nil {
		return nil, err
	}

	// Corriendo ya: no se abre otro. Se comprueba con la base, no solo en memoria,
	// porque tras un reinicio puede quedar un 'running' huérfano.
	s.abrir.Lock()
	defer s.abrir.Unlock()
	if running, err := s.store.RunningDeploymentFor(ctx, site.ID); err != nil {
		return nil, err
	} else if running != nil {
		return &DeployKickoff{DeploymentID: running.ID, Status: running.Status}, ErrDeployRunning
	}

	// El webhook no trae token: se registra como tal.
	actor := auth.Actor(ctx)
	if trigger == "webhook" {
		actor = "webhook"
	}
	dep, err := s.store.StartDeployment(ctx, store.StartParams{
		SiteID: site.ID, Slug: slug, Trigger: trigger, Actor: actor,
	})
	if err != nil {
		return nil, err
	}

	// Lanzar en background. El contexto NO es el del request: si el cliente
	// cancela o se va, el deploy sigue (que es lo que se espera de un 202).
	bgCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s.cancels.Store(dep.ID, cancel)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.runDeploy(bgCtx, site, dep)
	}()

	return &DeployKickoff{DeploymentID: dep.ID, Status: dep.Status}, nil
}

// runDeploy es el cuerpo del deploy: clona, publica, registra. Todo lo que hace
// queda en la tabla de eventos, que es lo que se lee en /deployments/{id}/logs.
func (s *Service) runDeploy(ctx context.Context, site *store.Site, dep *store.Deployment) {
	defer s.cancels.Delete(dep.ID)

	//Limite de concurrencia. Se toma con select+ctx para que un deploy
	//cancelado no se quede esperando un hueco para siempre.
	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	case <-ctx.Done():
		s.finishDeploy(ctx, dep, site, "cancelled", "cancelado antes de empezar", nil)
		return
	}

	ev := func(level, msg string) {
		// Un evento que falla no puede tumbar el deploy: el problema real estaría
		// en la base y ya se vería por otra parte.
		if err := s.store.AddEvent(context.WithoutCancel(ctx), dep.ID, site.ID, site.Slug, level, msg); err != nil {
			s.log.Error("no se pudo registrar el evento", "deployment", dep.ID, "err", err)
		}
	}

	// El log NO lleva la URL completa. source_url viene de la API y un usuario
	// podría haber guardado una con credenciales; escribirla en el log sacaría
	// ese secreto a un sitio accesible. Con el owner/repo basta para diagnosticar.
	ev("info", fmt.Sprintf("deploy %s: conectando con %s", dep.Trigger, soloOwnerRepo(site.SourceURL)))

	// Clonar a un temporal dentro del directorio del sitio. El clon devuelve el
	// SHA de HEAD, así que no hace falta un ls-remote previo para saberlo: medido,
	// ese ls-remote cuesta ~6 s contra Gitea y el clon otros ~6 s, y con él eran
	// 6 segundos por deploy para obtener un dato que el clon ya traía.
	tmp, err := s.deploy.TmpDir(site.Slug)
	if err != nil {
		s.finishDeploy(ctx, dep, site, "failed", err.Error(), nil)
		return
	}
	defer os.RemoveAll(tmp)

	commit, err := s.clonarAcotado(ctx, gitea.CloneOptions{
		URL: site.SourceURL, Branch: site.SourceBranch, DestDir: tmp,
	})
	if err != nil {
		ev("error", s.deploy.SinRutas("fallo al clonar: "+err.Error()))
		s.finishDeploy(ctx, dep, site, "failed", err.Error(), nil)
		return
	}
	ev("info", "rama "+site.SourceBranch+" en "+shortSHA(commit.SHA)+", clonado")

	// Recortar al subdir.
	fuente := tmp
	if site.Subdir != "" && site.Subdir != "." {
		fuente = filepath.Join(tmp, filepath.FromSlash(site.Subdir))
		if _, err := os.Stat(fuente); err != nil {
			msg := fmt.Sprintf("el subdir %q no existe en el repo", site.Subdir)
			ev("error", msg)
			s.finishDeploy(ctx, dep, site, "failed", msg, &commit.SHA)
			return
		}
		ev("info", "subdir "+site.Subdir)
	}

	// 4. Publicar con swap atómico.
	res, err := s.deploy.PublishFromDir(ctx, deploy.PublishOptions{
		Slug: site.Slug, SiteID: site.ID, SourceDir: fuente, Trigger: dep.Trigger,
		CommitSHA: commit.SHA, MaxVersions: site.MaxVersions,
	})
	if err != nil {
		ev("error", s.deploy.SinRutas("fallo al publicar: "+err.Error()))
		s.finishDeploy(ctx, dep, site, "failed", err.Error(), &commit.SHA)
		return
	}

	registrarFiltro(ev, res)
	ev("info", fmt.Sprintf("publicado v%d (%s, %d archivos)", res.Version, humanSize(res.SizeBytes), res.FileCount))

	// 5. Registrar el commit en la fila del deploy (ya se knew al abrirlo).
	if err := s.store.FinishDeployment(context.WithoutCancel(ctx), store.FinishParams{
		DeploymentID: dep.ID, Status: "success",
		Version: &res.Version, SizeBytes: &res.SizeBytes, CommitSHA: &commit.SHA,
	}); err != nil {
		s.log.Error("no se pudo cerrar el deploy", "deployment", dep.ID, "err", err)
	}
}

// maxOmitidosEnLog acota la línea del log: un repo puede traer miles.
const maxOmitidosEnLog = 20

// registrarFiltro deja en el log del deploy lo que no se publicó y los avisos.
func registrarFiltro(ev func(level, msg string), res deploy.PublishResult) {
	if n := len(res.Omitidos); n > 0 {
		lista := strings.Join(res.Omitidos[:min(n, maxOmitidosEnLog)], ", ")
		if n > maxOmitidosEnLog {
			lista += fmt.Sprintf(" y %d más", n-maxOmitidosEnLog)
		}
		ev("warn", fmt.Sprintf("no publicado por la lista de exclusión (%d): %s", n, lista))
	}
	for _, a := range res.Avisos {
		ev("warn", a+"; revisa antes de dejarlo publicado")
	}
}

// finishDeploy cierra un deploy fallido. Se separa de runDeploy porque hay tres
// caminos de fallo distintos (rama, clon, publicación) y los tres escriben igual.
func (s *Service) finishDeploy(ctx context.Context, dep *store.Deployment, site *store.Site, status, msg string, sha *string) {
	msg = s.deploy.SinRutas(msg)
	if err := s.store.FinishDeployment(context.WithoutCancel(ctx), store.FinishParams{
		DeploymentID: dep.ID, Status: status, Error: msg, CommitSHA: sha,
	}); err != nil {
		s.log.Error("no se pudo cerrar el deploy", "deployment", dep.ID, "err", err)
	}
}

// Stop cancela los deploys en curso. Lo llama main al recibir SIGTERM: un clon de
// git que se queda huérfano seguiría escribiendo en el directorio de sitios
// mientras el proceso muere.
// Stop cancela los deploys en curso y ESPERA a que terminen.
//
// La espera es la parte que no se puede omitir. Cancelar un contexto solo hace
// que el clon de git y la extracción paren en su próximo punto de control; el
// goroutine sigue vivo un rato más y hace escrituras (AddEvent,
// FinishDeployment). Si Close cierra la base mientras eso pasa, las escrituras
// fallan con "database is closed" y, en un reinicio real, el deploy se queda
// marcado como 'running' para siempre.
//
// El timeout es una red de seguridad: si un deploy se resiste (un git colgado), no
// se bloquea el apagado indefinidamente. main ya tiene un Shutdown de 20 s.
func (s *Service) Stop(timeout time.Duration) {
	s.cancels.Range(func(_, v any) bool {
		if cancel, ok := v.(context.CancelFunc); ok {
			cancel()
		}
		return true
	})
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	esperado := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(esperado)
	}()
	select {
	case <-esperado:
	case <-time.After(timeout):
		// Un deploy se resiste. Se registra y se sigue cerrando: es preferible
		// un "database is closed" en un log a no arrancar nunca.
		s.log.Warn("deploys en curso no terminaron antes del cierre",
			"timeout", timeout.String())
	}
}

// ListDeployments devuelve el historial de un slug.
func (s *Service) ListDeployments(ctx context.Context, slug string) ([]*store.Deployment, error) {
	return s.store.ListDeployments(ctx, slug)
}

// GetDeployment devuelve un deploy.
func (s *Service) GetDeployment(ctx context.Context, id int64) (*store.Deployment, error) {
	return s.store.GetDeployment(ctx, id)
}

// ListEvents devuelve los eventos de un deploy, que son sus logs.
func (s *Service) ListEvents(ctx context.Context, id int64) ([]*store.Event, error) {
	return s.store.ListEvents(ctx, id)
}

// Rollback devuelve el sitio a una versión anterior.
func (s *Service) Rollback(ctx context.Context, slug string, version int) error {
	// Con un deploy en curso, el que terminara último decidiría qué se sirve.
	s.abrir.Lock()
	defer s.abrir.Unlock()
	site, err := s.store.GetSite(ctx, slug)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("%w: %s", ErrSiteNotFound, slug)
		}
		return err
	}
	if running, err := s.store.RunningDeploymentFor(ctx, site.ID); err != nil {
		return err
	} else if running != nil {
		return fmt.Errorf("%w: deploy %d", ErrDeployRunning, running.ID)
	}
	return s.deploy.Rollback(ctx, slug, version)
}

// soloOwnerRepo extrae "owner/repo" de una URL de clonación y descarta el host,
// el esquema y cualquier credencial. Es lo que va al log.
func soloOwnerRepo(url string) string {
	s := url
	// quitar esquema
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	// quitar host
	if i := strings.Index(s, "/"); i >= 0 {
		s = s[i+1:]
	} else {
		return "(desconocida)"
	}
	// quitar credenciales si las hubiera (host@ o user:pass@ ya rotos)
	if i := strings.Index(s, "@"); i >= 0 {
		if j := strings.Index(s, "/"); j < 0 || j > i {
			s = s[i+1:]
		}
	}
	// quitar .git final
	s = strings.TrimSuffix(s, ".git")
	return s
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func humanSize(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	case n < 1024*1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	default:
		return fmt.Sprintf("%.1f GB", float64(n)/(1024*1024*1024))
	}
}

// generarSecreto crea un secreto para el webhook del sitio. 32 bytes ->
// base64url. Se usa crypto/rand, no math/rand: un secreto predecible es peor
// que ningún secreto, porque parece que hay uno.
func generarSecreto() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generar secreto: %w", err)
	}
	return "whsec_" + base64.RawURLEncoding.EncodeToString(b), nil
}

// marshalJSON es un helper para respuestas consistentes.
func marshalJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		// La respuesta ya salió; solo queda registrarlo.
		slog.Default().Error("no se pudo escribir la respuesta JSON", "err", err)
	}
}

// parseID extrae un id numérico de un path. Los patrones de Go 1.22 dan
// r.PathValue; si no está, es un bug de registro de rutas, no del cliente.
func parseID(r *http.Request, name string) (int64, error) {
	v := r.PathValue(name)
	if v == "" {
		return 0, fmt.Errorf("falta %s en la ruta", name)
	}
	id, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s no es un número: %q", name, v)
	}
	if id <= 0 {
		return 0, fmt.Errorf("%s debe ser positivo: %d", name, id)
	}
	return id, nil
}
