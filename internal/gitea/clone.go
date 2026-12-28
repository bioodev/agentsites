// Package gitea clona repositorios de un forge compatible con Gitea.
//
// La decisión de cómo pasar el token está medida, no elegida por gusto. Con el
// token en la URL (`https://user:token@host/repo.git`), git lo escribe en
// `.git/config` como remoto y de ahí a cualquier respaldo, log o copia del árbol
// de trabajo. Con un `credential.helper` en línea tampoco aparece en disco, pero
// sí en la línea de comandos, visible en `ps` para cualquier proceso del host.
// Aquí se usa `GIT_CONFIG_*` por entorno: el token viaja en el entorno del proceso
// hijo, que no aparece en `ps` y no se escribe en ningún archivo.
package gitea

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// Errores de la clonación. El handler los traduce a mensajes de deploy, así que
// conviene distinguirlos: "el token falló" y "el repo no existe" son diagnósticos
// distintos para quien lee el error.
var (
	ErrNoToken   = errors.New("falta el token de Gitea")
	ErrAuth      = errors.New("Gitea rechazó la autenticación (token inválido o sin permisos)")
	ErrNotFound  = errors.New("el repositorio o la rama no existe")
	ErrGitFailed = errors.New("git falló")
	ErrUnsafeURL = errors.New("URL de repositorio no permitida")
)

// Client clona repositorios usando el binario de git del sistema. No se usa
// go-git a propósito: falta soporte de algunas operaciones y, más importante,
// el binario de git ya está en la imagen y es el que sabe hablar con el
// credential helper de Gitea.
type Client struct {
	opts ClientOptions
}

// ClientOptions son los datos de conexión.
type ClientOptions struct {
	Token  string // token de servicio, de la variable de entorno
	User   string // usuario para el credential helper
	WebURL string // base web del forge, para construir URLs de commit

	// Timeout por comando git. 0 = 10 minutos. Un clon de un repo grande
	// legitimately tarda; lo que no puede es colgarse para siempre y dejar un
	// deploy en estado "running" eterno.
	Timeout time.Duration
}

// New valida las opciones. Sin token no se construye: es preferible que el
// arranque falle a que cada deploy falle con un error de autenticación.
func New(opts ClientOptions) (*Client, error) {
	if opts.Token == "" {
		return nil, ErrNoToken
	}
	if opts.User == "" {
		// Gitea acepta cualquier usuario si el token es válido; el nombre solo
		// importa para el log. Poner algo evita el prompt interactivo.
		opts.User = "oauth2"
	}
	opts.WebURL = strings.TrimRight(opts.WebURL, "/")
	if opts.Timeout <= 0 {
		opts.Timeout = 10 * time.Minute
	}
	return &Client{opts: opts}, nil
}

// CloneOptions son los datos de una clonación.
type CloneOptions struct {
	URL     string // https://forge/owner/repo.git
	Branch  string
	DestDir string // debe existir su padre; el clon va dentro
}

// Commit identifica lo que se clonó.
type Commit struct {
	SHA  string
	Ref  string
	When time.Time
}

// Clone clona el repo en DestDir y devuelve el commit de HEAD.
//
// Si algo falla, borra DestDir: un clon a medias en un directorio con el nombre
// del deploy sería tomado por bueno en el siguiente paso, y publicar medio repo
// es peor que no publicar nada.
func (c *Client) Clone(ctx context.Context, o CloneOptions) (Commit, error) {
	if err := c.validarURL(o.URL); err != nil {
		return Commit{}, err
	}
	if o.Branch == "" {
		o.Branch = "main"
	}
	if o.DestDir == "" {
		return Commit{}, errors.New("Clone: DestDir vacío")
	}

	// El destino tiene que estar vacío: git clone falla si existe con contenido,
	// pero un directorio vacío previo Ok. Se limpia para que un reintento no
	// choque con restos del intento anterior.
	if err := os.RemoveAll(o.DestDir); err != nil {
		return Commit{}, fmt.Errorf("limpiar %s: %w", o.DestDir, err)
	}
	if err := os.MkdirAll(filepath.Dir(o.DestDir), 0o755); err != nil {
		return Commit{}, fmt.Errorf("crear padre de %s: %w", o.DestDir, err)
	}

	args := []string{
		"clone",
		"--quiet",      // sin "Cloning into <ruta>", que tapaba la causa del fallo
		"--depth", "1", // sin historia: en un repo grande son cientos de MB inútiles
		"--single-branch",
		"--branch", o.Branch,
		"--no-tags",
		"--config", "core.symlinks=false", // algunos volúmenes no los soportan
		"--", // corta la interprétation de opciones: una URL que empiece por - no se toma como flag
		o.URL,
		o.DestDir,
	}

	// git clone recibe el destino como argumento y lo crea él. NO se pone cmd.Dir
	// a esa ruta: el directorio no existe todavía y exec falla con "chdir ...: no
	// such file or directory" antes de que git arranque (medido: el error llegaba
	// como "git falló: sin salida de git" porque no hubo salida que clasificar).
	// El directorio de trabajo es el padre, que sí existe.
	if err := c.runGit(ctx, filepath.Dir(o.DestDir), args...); err != nil {
		// Falló: no dejar restos. Un directorio a medias es un peligro.
		os.RemoveAll(o.DestDir)
		return Commit{}, err
	}

	return c.head(ctx, o.DestDir)
}

// head lee el commit actual del clon.
func (c *Client) head(ctx context.Context, dir string) (Commit, error) {
	var out Commit
	run := func(args ...string) (string, error) {
		cmd := c.gitCmd(ctx, dir, args...)
		b, err := cmd.Output()
		if err != nil {
			return "", c.classify(err, string(b))
		}
		return strings.TrimSpace(string(b)), nil
	}
	sha, err := run("rev-parse", "HEAD")
	if err != nil {
		return out, fmt.Errorf("leer HEAD: %w", err)
	}
	out.SHA = sha
	out.Ref, _ = run("rev-parse", "--abbrev-ref", "HEAD")
	if when, err := run("log", "-1", "--format=%cI"); err == nil {
		if t, perr := time.Parse(time.RFC3339, when); perr == nil {
			out.When = t
		}
	}
	return out, nil
}

// LatestSHA consulta el SHA de la rama sin clonar. Lo usará el webhook (Task 7)
// para decidir si el push que llegó cambia algo antes de pagar un clon completo;
// por eso no se usa en el deploy normal, que ya obtiene el SHA del clon.
//
// En un deploy de contenido estático esto no ahorra trabajo: siempre hay algo que
// publicar. En un webhook sí: si el SHA es el mismo que el del último deploy, se
// puede responder 200 sin clonar.
func (c *Client) LatestSHA(ctx context.Context, url, branch string) (string, error) {
	if branch == "" {
		branch = "main"
	}
	cmd := c.gitCmd(ctx, "", "ls-remote", "--heads", url, "refs/heads/"+branch)
	b, err := cmd.Output()
	if err != nil {
		return "", c.classify(err, string(b))
	}
	line := strings.TrimSpace(string(b))
	if line == "" {
		return "", fmt.Errorf("%w: la rama %q no existe en %s", ErrNotFound, branch, url)
	}
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return "", fmt.Errorf("%w: respuesta vacía de ls-remote", ErrGitFailed)
	}
	return fields[0], nil
}

// CommitURL construye el enlace web de un commit, para que la UI pueda mostrarlo.
// Se usa WebURL (https) y no el html_url de la API: la instancia declara ROOT_URL
// con http y los enlaces http se rompen al abrirlos desde una página https.
func (c *Client) CommitURL(sha string) string {
	if sha == "" || c.opts.WebURL == "" {
		return ""
	}
	return c.opts.WebURL + "/commit/" + sha
}

// validarURL restringe el esquema a https (y http solo contra loopback, para
// pruebas). Sin esto, un source_url de "file:///etc" o "ext::" haría que git
// leyera el sistema de ficheros local o ejecutara un comando: el source_url viene
// de la API y quien lo controla no siempre es el dueño del servicio.
// ValidateSourceURL comprueba que un source_url sea seguro de clonar, sin
// necesidad de un Client. Existe para el camino de creación de sitios cuando el
// servicio no tiene token de Gitea: la validación de la URL no depende del
// token, y aceptarla solo cuando hay token haría que un servicio sin credenciales
// aceptara "file:///etc" y fallara al desplegar.
func ValidateSourceURL(raw string) error {
	return validarURLComun(nil, raw)
}

// ValidateURL comprueba que un source_url sea seguro de clonar. Es pública
// porque la validación tiene que ocurrir en dos momentos distintos: al crear el
// sitio (para rechazar lo peligroso antes de guardarlo) y al desplegar (porque
// entre ambas cosas el valor de la base pudo cambiar).
func (c *Client) ValidateURL(raw string) error {
	return validarURLComun(c, raw)
}

func (c *Client) validarURL(raw string) error {
	return validarURLComun(c, raw)
}

// validarURLComun es la validación de verdad; c puede ser nil.
func validarURLComun(c *Client, raw string) error {
	if raw == "" {
		return fmt.Errorf("%w: URL vacía", ErrUnsafeURL)
	}
	// Subcadenas de git que ejecutan comandos o abren otros transportes. Se miran
	// antes de parsear, por si alguna sobrevive a url.Parse.
	for _, peligroso := range []string{"ext::", "fd::", "git::", "--upload-pack", "-c "} {
		if strings.Contains(raw, peligroso) {
			return fmt.Errorf("%w: contiene %q", ErrUnsafeURL, peligroso)
		}
	}
	// Si url.Parse falla, su error contiene la URL entera: no se devuelve.
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%w: URL no válida", ErrUnsafeURL)
	}
	// Credenciales embebidas: acabarían en .git/config o en el log. No se repite
	// la URL, porque llevaría la clave.
	if u.User != nil {
		return fmt.Errorf("%w: la URL lleva credenciales; usa solo la https sin usuario", ErrUnsafeURL)
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("%w: %q no tiene host", ErrUnsafeURL, raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		// http solo contra loopback: es como se prueba en local y no sale de la
		// máquina. A cualquier otro host, el token viajaría en claro por la red.
		ip := net.ParseIP(host)
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return fmt.Errorf("%w: %q (usa https, o http solo contra localhost)", ErrUnsafeURL, raw)
		}
	default:
		return fmt.Errorf("%w: %q solo admite https", ErrUnsafeURL, raw)
	}
	return nil
}

// gitCmd construye el comando git con el entorno de autenticación.
//
// Lo que se hace aquí, y por qué:
//   - GIT_TERMINAL_PROMPT=0: sin prompt interactivo. Sin esto, un clon a un repo
//     que pide credenciales se queda esperando una entrada que nunca llega, y el
//     deploy queda "running" para siempre.
//   - GIT_ASKPASS=/bin/true: si aun así se pide una contraseña, responde vacío en
//     vez de colgar.
//   - GIT_CONFIG_* (no -c): el helper lleva el token. Con `-c credential.helper=...`
//     el token iría en la línea de comandos, visible en `ps` para todo el host.
//     Con el entorno, no.
//   - GIT_CONFIG_GLOBAL=/dev/null y GIT_CONFIG_SYSTEM=/dev/null: aísla el config
//     de la máquina. Medido: con un credential.helper global por host, git
//     responde con ESA credencial aunque se le pida otra, y un test de "token
//     inválido" pasa sin querer. En el contenedor puede haber un ~/.gitconfig
//     heredado de la imagen base.
func (c *Client) gitCmd(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	// git delega en hijos (git-remote-https). Sin matar el grupo entero, el hijo
	// conserva las tuberías y la orden no termina al cancelar.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	if dir != "" {
		cmd.Dir = dir
	}
	helper := fmt.Sprintf("!f() { echo username=%s; echo \"password=%s\"; }; f", c.opts.User, c.opts.Token)
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		// classify compara textos en inglés.
		"LC_ALL=C",
		"GIT_ASKPASS=/bin/true",
		// Aislar el config de la máquina. Medido: con un credential.helper global
		// por host, git responde con ESA credencial aunque se le pida otra, y un
		// test de "token inválido" pasa sin querer. En el contenedor puede haber un
		// ~/.gitconfig heredado de la imagen base.
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
	)
	// El helper lleva el token en el entorno, no en la línea de comandos. Se ata
	// al origen del Gitea configurado: el source_url lo elige quien usa la API, y
	// un helper global entregaría el token a cualquier servidor que lo pidiera.
	if origen := origenDe(c.opts.WebURL); origen != "" {
		cmd.Env = append(cmd.Env,
			"GIT_CONFIG_COUNT=1",
			"GIT_CONFIG_KEY_0=credential."+origen+".helper",
			"GIT_CONFIG_VALUE_0="+helper,
		)
	}
	return cmd
}

// origenDe devuelve esquema://host[:puerto] de una URL, o "" si no los tiene.
func origenDe(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// runGit ejecuta un comando git y convierte el fallo en un error con sentido.
func (c *Client) runGit(ctx context.Context, dir string, args ...string) error {
	ctx, cancelar := context.WithTimeout(ctx, c.opts.Timeout)
	defer cancelar()
	cmd := c.gitCmd(ctx, dir, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		// Si git ni arrancó (no existe, sin permiso), no hay salida que clasificar
		// y el error sería "sin salida de git": inútil para diagnosticar. En ese
		// caso el propio err de exec dice qué pasa.
		salida := stderr.String() + stdout.String()
		if salida == "" && err != nil {
			return fmt.Errorf("%w: %v", ErrGitFailed, err)
		}
		return c.classify(err, salida)
	}
	return nil
}

// classify convierte la salida de git en un error distinguible. Sin esto, un
// token caducado y un repo inexistente devuelven el mismo texto y quien lee el
// error no sabe si arreglar la credencial o la configuración.
func (c *Client) classify(err error, output string) error {
	// ANTES de clasificar: la salida de git puede contener el token. Cuando una
	// autenticación falla, git imprime la URL con las credenciales:
	//   "fatal: Authentication failed for 'https://user:TOKEN@host/repo.git'"
	// y si eso llega al error acaba en el log del deploy, que es un log accesible.
	// Sin esta redacción, un token caducado queda escrito en el registro cada vez
	// que se intenta un deploy, que es justo cuando más confidentiality importa.
	limpia := c.redactar(output)

	out := strings.ToLower(limpia)
	switch {
	case strings.Contains(out, "authentication failed"),
		strings.Contains(out, "unauthorized"),
		strings.Contains(out, "403 forbidden"),
		strings.Contains(out, "403"),
		strings.Contains(out, "invalid username or password"),
		strings.Contains(out, "access denied"),
		strings.Contains(out, "failed to authenticate"):
		return fmt.Errorf("%w: %s", ErrAuth, primeraLinea(limpia))
	case strings.Contains(out, "repository not found"),
		strings.Contains(out, "not found"),
		strings.Contains(out, "does not exist"),
		strings.Contains(out, "remote branch") && strings.Contains(out, "not found"):
		return fmt.Errorf("%w: %s", ErrNotFound, primeraLinea(limpia))
	default:
		return fmt.Errorf("%w: %s", ErrGitFailed, primeraLinea(limpia))
	}
}

// redactar quita el token y cualquier contraseña embebida en una URL de la salida
// de git. Se hace por expresión regular sobre el patrón user:pass@ porque no se
// sabe de dónde vino el texto.
func (c *Client) redactar(s string) string {
	if s == "" {
		return s
	}
	if c.opts.Token != "" {
		s = strings.ReplaceAll(s, c.opts.Token, "<token>")
	}
	//=user:pass@ en cualquier URL, por si el token no es el de este cliente.
	limpia := urlCredenciales.ReplaceAllString(s, "$1<credenciales>@")
	return limpia
}

var urlCredenciales = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^/\s:@]+:[^/\s@]*@`)

// primeraLinea recorta el error a algo que quepa en un mensaje de deploy. git
// escribe varias líneas de contexto que en un log de un solo evento son ruido.
func primeraLinea(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	if s == "" {
		return "sin salida de git"
	}
	return s
}
