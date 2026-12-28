package httpapi

import (
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Pruebas adversarias de lo que alcanza un token de agente al crear sitios desde
// URLs arbitrarias. Todo corre contra servidores locales de prueba.

// repoLocal crea un repo en raiz/nombre con los archivos y symlinks indicados.
func repoLocal(t *testing.T, raiz, nombre string, archivos, enlaces map[string]string) {
	t.Helper()
	dir := filepath.Join(raiz, nombre)
	for ruta, contenido := range archivos {
		p := filepath.Join(dir, ruta)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(contenido), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for ruta, destino := range enlaces {
		if err := os.Symlink(destino, filepath.Join(dir, ruta)); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"add", "-A", "-f"},
		{"-c", "user.name=t", "-c", "user.email=t@example.test", "-c", "commit.gpgsign=false", "commit", "-qm", "x"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
}

// forjaLocal sirve los repos por HTTP inteligente. Con clave, exige Basic auth.
func forjaLocal(t *testing.T, raiz, clave string) *httptest.Server {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("sin git")
	}
	backend := &cgi.Handler{Path: git, Args: []string{"http-backend"},
		Env: []string{"GIT_PROJECT_ROOT=" + raiz, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_NOSYSTEM=1"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pass, ok := r.BasicAuth(); clave != "" && (!ok || pass != clave) {
			w.Header().Set("WWW-Authenticate", `Basic realm="forja"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func servidorConForja(t *testing.T, webURL string) *Server {
	t.Helper()
	cfg := testConfig(t.TempDir())
	cfg.GiteaToken = "token-de-servicio-falso"
	cfg.GiteaWebURL = webURL
	s, err := New(cfg, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// desplegarComo dispara el deploy y espera a que termine.
func desplegarComo(t *testing.T, s *Server, token, slug string) map[string]any {
	t.Helper()
	rec := con(s, token, "POST", "/api/v1/sites/"+slug+"/deploy", "")
	quiero(t, rec, http.StatusAccepted)
	id, err := strconv.ParseInt(filepath.Base(rec.Header().Get("Location")), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return esperarDeploy(t, s, id, 20*time.Second)
}

// Un agente apunta source_url a un servicio interno en loopback y el servidor
// hace la petición por él (SSRF).
func TestAdversarioAgenteSSRFLoopback(t *testing.T) {
	var golpes atomic.Int32
	interno := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		golpes.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer interno.Close()

	s := servidorConForja(t, "https://gitea.ejemplo.test")
	agente := crearToken(t, s, "agente")
	rec := con(s, agente, "POST", "/api/v1/sites",
		`{"slug":"sonda","source_url":"`+interno.URL+`/admin"}`)
	if rec.Code == http.StatusCreated {
		desplegarComo(t, s, agente, "sonda")
	}
	if golpes.Load() > 0 {
		t.Errorf("el servicio interno recibió %d peticiones por orden de un agente", golpes.Load())
	}
}

// Las direcciones privadas y de metadatos pasan la validación por https.
func TestAdversarioAgenteURLsInternas(t *testing.T) {
	s := servidorConForja(t, "https://gitea.ejemplo.test")
	agente := crearToken(t, s, "agente")
	for i, u := range []string{
		"https://169.254.169.254/latest", "https://10.0.0.1/r.git", "https://192.168.1.1/r.git",
		"https://[::1]:8443/r.git", "https://agentsites-api:8080/r.git", "http://localhost:2019/config",
		"https://otro-host.ejemplo.test/a/b.git",
	} {
		rec := con(s, agente, "POST", "/api/v1/sites",
			`{"slug":"u`+strconv.Itoa(i)+`","source_url":"`+u+`"}`)
		if rec.Code == http.StatusCreated {
			t.Errorf("el agente creó un sitio con %s", u)
		}
	}
}

// Esquemas que ejecutan órdenes o leen el disco: deben rechazarse.
func TestAdversarioAgenteEsquemasPeligrosos(t *testing.T) {
	s := servidorConForja(t, "https://gitea.ejemplo.test")
	agente := crearToken(t, s, "agente")
	for _, u := range []string{
		"file:///etc", "ext::sh -c id", "ssh://git@h/r.git", "git@h:r.git", "/etc", "../r",
		"--upload-pack=id", "https://u:p@h/r.git", "http://127.0.0.1.ejemplo.test/r.git", "http://0.0.0.0/r",
	} {
		rec := con(s, agente, "POST", "/api/v1/sites", `{"slug":"mala","source_url":"`+u+`"}`)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%q = %d, quiero 400", u, rec.Code)
		}
	}
}

// Diputado confundido: el agente elige cualquier repo del Gitea configurado y el
// servicio lo clona con SU token y lo publica sin autenticación.
func TestAdversarioAgentePublicaRepoPrivado(t *testing.T) {
	raiz := t.TempDir()
	repoLocal(t, raiz, "privado.git", map[string]string{
		"index.html": "x", "claves.txt": "secreto-del-repo-privado",
	}, nil)
	forja := forjaLocal(t, raiz, "token-de-servicio-falso")
	s := servidorConForja(t, forja.URL)
	agente := crearToken(t, s, "agente")

	rec := con(s, agente, "POST", "/api/v1/sites",
		`{"slug":"fuga","source_url":"`+forja.URL+`/privado.git","subdir":"."}`)
	if rec.Code != http.StatusCreated {
		return // rechazarlo es correcto
	}
	d := desplegarComo(t, s, agente, "fuga")
	b, err := os.ReadFile(filepath.Join(s.cfg.SitesDir, "fuga", "current", "claves.txt"))
	if err == nil {
		t.Errorf("un agente publicó el repo privado (%v): %q", d["status"], b)
	} else {
		t.Logf("deploy: %v %v", d["status"], d["error"])
	}
}

// Desde un repo tampoco deben publicarse ocultos ni seguirse symlinks.
func TestAdversarioRepoConOcultosYSymlinks(t *testing.T) {
	raiz := t.TempDir()
	repoLocal(t, raiz, "sitio.git", map[string]string{
		"index.html": "x", ".claude/settings.json": "{}", ".agents/a.md": "a", ".env": "K=1",
	}, map[string]string{"fuga": "/etc/hostname"})
	forja := forjaLocal(t, raiz, "")
	s := servidorConForja(t, forja.URL)
	quiero(t, do(t, s, "POST", "/api/v1/sites",
		map[string]string{"slug": "repo", "source_url": forja.URL + "/sitio.git", "subdir": "."}), 201)
	if d := desplegarComo(t, s, testToken, "repo"); d["status"] != "success" {
		t.Fatalf("deploy: %v %v", d["status"], d["error"])
	}
	actual := filepath.Join(s.cfg.SitesDir, "repo", "current")
	for _, p := range []string{".git", ".claude", ".agents", ".env"} {
		if _, err := os.Lstat(filepath.Join(actual, p)); err == nil {
			t.Errorf("se publicó %s", p)
		}
	}
	if fi, err := os.Lstat(filepath.Join(actual, "fuga")); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		t.Error("se publicó un symlink del repo")
	}
}

// El filtro de ocultos no mira la raíz: con subdir se publica una carpeta oculta
// del repo (.claude, .agents).
func TestAdversarioSubdirOculto(t *testing.T) {
	s := newTestServerFull(t)
	agente := crearToken(t, s, "agente")
	for i, sub := range []string{".claude", ".agents", ".git", "dist/.claude"} {
		rec := con(s, agente, "POST", "/api/v1/sites", `{"slug":"o`+strconv.Itoa(i)+
			`","source_url":"https://gitea.example.com/a/b.git","subdir":"`+sub+`"}`)
		if rec.Code == http.StatusCreated {
			t.Errorf("se aceptó subdir %q", sub)
		}
	}
	rec := con(s, agente, "POST", "/api/v1/sites",
		`{"slug":"pp","source_url":"https://gitea.example.com/a/b.git","subdir":"a/../.."}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "..") {
		t.Errorf("subdir con .. = %d %s", rec.Code, rec.Body)
	}
}

// Disparos simultáneos del mismo sitio: solo uno puede quedar en curso.
func TestAdversarioDeploysSimultaneos(t *testing.T) {
	raiz := t.TempDir()
	repoLocal(t, raiz, "sitio.git", map[string]string{"index.html": "x"}, nil)
	forja := forjaLocal(t, raiz, "")
	s := servidorConForja(t, forja.URL)
	quiero(t, do(t, s, "POST", "/api/v1/sites",
		map[string]string{"slug": "carrera", "source_url": forja.URL + "/sitio.git", "subdir": "."}), 201)
	for ronda := 0; ronda < 10 && !t.Failed(); ronda++ {
		var aceptados atomic.Int32
		var wg sync.WaitGroup
		listo := make(chan struct{})
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-listo
				if do(t, s, "POST", "/api/v1/sites/carrera/deploy", nil).Code == http.StatusAccepted {
					aceptados.Add(1)
				}
			}()
		}
		close(listo)
		wg.Wait()
		s.service.wg.Wait()
		if n := aceptados.Load(); n > 1 {
			t.Errorf("ronda %d: %d deploys aceptados a la vez para el mismo sitio", ronda, n)
		}
	}
}
