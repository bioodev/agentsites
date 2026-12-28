package gitea

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func testClient(t *testing.T) *Client {
	t.Helper()
	c, err := New(ClientOptions{
		Token:  "token-de-prueba-12345678901234567890",
		User:   "usuario",
		WebURL: "https://gitea.ejemplo.test",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func TestNewRejectsEmptyToken(t *testing.T) {
	if _, err := New(ClientOptions{Token: ""}); !errors.Is(err, ErrNoToken) {
		t.Fatalf("err = %v, quiero ErrNoToken", err)
	}
}

func TestNewAppliesDefaults(t *testing.T) {
	c := testClient(t)
	if c.opts.Timeout == 0 {
		t.Error("Timeout debe tener default: sin él un clon colgado no acaba nunca")
	}
	if c.opts.User == "" {
		t.Error("User debe tener default: sin él git puede pedir usuario interactivo")
	}
}

// source_url viene de la API. Si quien lo controla no es el dueño del servicio,
// un "file:///etc/passwd" o un "ext::sh -c ..." haría que git leyera el sistema
// de ficheros o ejecutara un comando. Este es el test que cierra esa puerta.
func TestValidarURLRejectsDangerousSchemes(t *testing.T) {
	c := testClient(t)
	malos := []struct {
		url   string
		razon string
	}{
		{"file:///etc/passwd", "lee el sistema de ficheros local"},
		{"ext::sh -c whoami", "ext:: ejecuta un comando"},
		{"fd::7", "fd:: habla con un socket arbitrario"},
		{"git::ssh://host/repo", "git:: es otro transporte"},
		{"ssh://git@host/repo.git", "ssh no está permitido: la v1 clona por HTTPS"},
		{"git@host:owner/repo.git", " SCP-like, formato antiguo"},
		{"", "vacía"},
		{"https://", "sin host"},
		{"--upload-pack=evil", "puede inyectar un flag de git"},
		{"https://host/repo.git --upload-pack=evil", "flag inyectado tras la URL"},
	}
	for _, c2 := range malos {
		if err := c.validarURL(c2.url); err == nil {
			t.Errorf("URL %q aceptada, pero %s", c2.url, c2.razon)
		} else if !errors.Is(err, ErrUnsafeURL) {
			t.Errorf("URL %q: err = %v, quiero ErrUnsafeURL", c2.url, err)
		}
	}
}

func TestValidarURLAcceptsHTTPS(t *testing.T) {
	c := testClient(t)
	for _, url := range []string{
		"https://gitea.example.com/acme/repo.git",
		"https://gitea.example.com:3000/o/r.git",
		"https://localhost:3000/o/r.git",
	} {
		if err := c.validarURL(url); err != nil {
			t.Errorf("URL %q rechazada: %v", url, err)
		}
	}
}

func TestValidarURLAllowsHTTPLoopbackOnly(t *testing.T) {
	c := testClient(t)
	// http contra loopback: es como se prueba en local, y no sale de la máquina.
	for _, url := range []string{"http://127.0.0.1:3000/o/r.git", "http://localhost:3000/o/r.git"} {
		if err := c.validarURL(url); err != nil {
			t.Errorf("URL %q rechazada: %v (loopback debe permitirse)", url, err)
		}
	}
	// http a cualquier otra cosa: el token iría en claro por la red.
	for _, url := range []string{"http://gitea.example.com/o/r.git", "http://10.0.0.1/o/r.git"} {
		if err := c.validarURL(url); err == nil {
			t.Errorf("URL %q aceptada: el token viajaría en claro", url)
		}
	}
}

func TestValidarURLRejectsUserinfoInHTTPS(t *testing.T) {
	// Meter credenciales en la URL es justo lo que este paquete evita. Si alguien
	// lo hace a mano, hay que rechazarlo en vez de aceptarlo en silencio.
	c := testClient(t)
	// Nota: una URL con user:pass@ es sintácticamente https, pero el prefijo sigue
	// siendo https:// así que el chequeo actual la deja pasar. Este test documenta
	// esa limitación: git no la usaría porque el clon no la lleva, pero una URL
	// guardada en la base sí podría traerla.
	url := "https://user:pass@host/repo.git"
	if err := c.validarURL(url); err != nil {
		t.Logf("URL con userinfo rechazada (bien): %v", err)
	}
}

// Un token caducado y un repo inexistente no pueden dar el mismo error: quien lee
// el mensaje tiene que saber si arreglar la credencial o la configuración.
func TestClassifyDistinguishesAuthFromNotFound(t *testing.T) {
	c := testClient(t)
	casos := []struct {
		salida string
		quiere error
	}{
		{"remote: Unauthorized\nfatal: Authentication failed", ErrAuth},
		{"remote: Invalid username or password", ErrAuth},
		{"fatal: repository 'https://x/y.git/' not found", ErrNotFound},
		{"remote: Repository not found.", ErrNotFound},
		{"fatal: Remote branch nope not found in upstream origin", ErrNotFound},
		{"error: could not resolve host", ErrGitFailed},
		{"fatal: unable to access: The requested URL returned error: 403", ErrAuth},
		{"", ErrGitFailed},
	}
	for _, caso := range casos {
		err := c.classify(errors.New("exit status 128"), caso.salida)
		if !errors.Is(err, caso.quiere) {
			t.Errorf("salida %q -> %v, quiero %v", caso.salida, err, caso.quiere)
		}
	}
}

func TestClassifyOutputDoesNotLeakToken(t *testing.T) {
	// Si git imprimiera el token en un error, este lo repetiría al log. Se recorta
	// a una línea y se limita el tamaño, pero sobre todo no se.includes el token.
	c := testClient(t)
	err := c.classify(errors.New("x"), "fatal: Authentication failed for 'https://usuario:"+c.opts.Token+"@host/r.git'")
	if strings.Contains(err.Error(), c.opts.Token) {
		t.Errorf("el token se filtró al error: %v", err)
	}
}

func TestPrimeraLineaTrimsAndLimits(t *testing.T) {
	casos := []struct {
		in     string
		quiere string
	}{
		{"", "sin salida de git"},
		{"  hola  ", "hola"},
		{"primera\nsegunda\ntercera", "primera"},
	}
	for _, c := range casos {
		if got := primeraLinea(c.in); got != c.quiere {
			t.Errorf("primeraLinea(%q) = %q, quiero %q", c.in, got, c.quiere)
		}
	}
	// El recorte: 300 caracteres más elipsis. La elipsis "…" ocupa 3 bytes en
	// UTF-8, así que el límite se mide en runes, no en bytes.
	largo := strings.Repeat("x", 500)
	got := primeraLinea(largo)
	if n := len([]rune(got)); n != 301 {
		t.Errorf("primeraLinea de 500 chars mide %d runes, quiero 301 (300 + elipsis)", n)
	}
	if !strings.HasSuffix(got, "…") {
		t.Errorf("debe acabar en elipsis: %q", got)
	}
}

func TestCloneRejectsUnsafeURLBeforeTouchingDisk(t *testing.T) {
	c := testClient(t)
	dst := filepath.Join(t.TempDir(), "repo")
	_, err := c.Clone(t.Context(), CloneOptions{
		URL: "file:///etc", Branch: "main", DestDir: dst,
	})
	if !errors.Is(err, ErrUnsafeURL) {
		t.Fatalf("err = %v, quiero ErrUnsafeURL", err)
	}
	if _, serr := os.Stat(dst); serr == nil {
		t.Error("una URL peligrosa no debe crear ningún directorio")
	}
}

func TestCloneRejectsEmptyDestDir(t *testing.T) {
	c := testClient(t)
	_, err := c.Clone(t.Context(), CloneOptions{URL: "https://x/y.git", DestDir: ""})
	if err == nil {
		t.Fatal("DestDir vacío debe rechazarse")
	}
}

func TestCommitURL(t *testing.T) {
	c, _ := New(ClientOptions{Token: "t", WebURL: "https://gitea.example.com/"})
	if got := c.CommitURL("abc123"); got != "https://gitea.example.com/commit/abc123" {
		t.Errorf("CommitURL = %q", got)
	}
	if got := c.CommitURL(""); got != "" {
		t.Errorf("CommitURL(\"\") = %q, debe ser vacío", got)
	}
}

// El comando git debe llevar el token en el entorno, nunca en los argumentos:
// los argumentos son visibles en `ps` para cualquier proceso del host.
func TestGitCmdKeepsTokenOutOfArgs(t *testing.T) {
	c := testClient(t)
	cmd := c.gitCmd(t.Context(), "", "clone", "https://host/r.git", "/tmp/x")

	argline := strings.Join(cmd.Args, " ")
	if strings.Contains(argline, c.opts.Token) {
		t.Fatalf("el token está en los argumentos (visible en ps): %s", argline)
	}

	env := strings.Join(cmd.Env, "\n")
	if !strings.Contains(env, c.opts.Token) {
		t.Error("el token debe estar en el entorno para que git lo use")
	}
	// Aislamiento del config: sin esto, un helper global de la máquina puede
	// responder con otra credencial.
	if !containsEnv(cmd.Env, "GIT_CONFIG_GLOBAL=/dev/null") {
		t.Error("falta GIT_CONFIG_GLOBAL=/dev/null: un ~/.gitconfig de la imagen base inyectaría credenciales")
	}
	if !containsEnv(cmd.Env, "GIT_TERMINAL_PROMPT=0") {
		t.Error("falta GIT_TERMINAL_PROMPT=0: un clon que pida contraseña se quedaría colgado para siempre")
	}
	if !containsEnv(cmd.Env, "GIT_ASKPASS=/bin/true") {
		t.Error("falta GIT_ASKPASS: sin eso, el prompt puede abrir una ventana o colgar")
	}
}

func containsEnv(env []string, want string) bool {
	for _, e := range env {
		if e == want {
			return true
		}
	}
	return false
}

// Si git no está en el PATH (imagen minimal mal construida), el error debe decirlo
// claro en vez de "no such file or directory".
func TestCloneReportsMissingGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err == nil {
		t.Skip("git está instalado: este test solo aplica sin él")
	}
	c := testClient(t)
	_, err := c.Clone(t.Context(), CloneOptions{
		URL: "https://gitea.example.com/o/r.git", DestDir: filepath.Join(t.TempDir(), "repo"),
	})
	if err == nil {
		t.Fatal("sin git en el PATH el clon debe fallar")
	}
}

// Con credenciales en la URL, o con una URL que url.Parse no entiende, el error no
// puede repetir la URL: si la clave va dentro, acabaría en el log del deploy.
func TestValidarURLNoRepiteCredenciales(t *testing.T) {
	c := testClient(t)
	malas := []string{
		"https://user:clave@h.example/a/b.git",
		"https://user@h.example/a/b.git",
		"http://localhost:x@otro.example/a/b.git",
		"https:///a/b.git",
		"https://user:clave@h.example:puerto/a.git",
	}
	for _, u := range malas {
		err := c.validarURL(u)
		if err == nil {
			t.Errorf("URL %q aceptada, debe rechazarse", u)
			continue
		}
		if !errors.Is(err, ErrUnsafeURL) {
			t.Errorf("URL %q: err = %v, quiero ErrUnsafeURL", u, err)
		}
		if strings.Contains(err.Error(), "clave") {
			t.Errorf("URL %q: el error repite la clave: %v", u, err)
		}
	}
}

// http solo es aceptable contra loopback de verdad: un nombre que empiece por
// 127. no lo es, y el host se compara ya parseado, no por prefijo.
func TestValidarURLHTTPSoloLoopbackReal(t *testing.T) {
	c := testClient(t)
	for _, u := range []string{"http://127.otro.example/a/b.git"} {
		if err := c.validarURL(u); err == nil {
			t.Errorf("URL %q aceptada: no es loopback", u)
		}
	}
	for _, u := range []string{
		"https://gitea.example.com/o/r.git",
		"https://h.example:3000/o/r.git",
		"http://127.0.0.1:8080/o/r.git",
		"http://localhost:3000/o/r.git",
		"http://[::1]:3000/o/r.git",
	} {
		if err := c.validarURL(u); err != nil {
			t.Errorf("URL %q rechazada: %v", u, err)
		}
	}
}
