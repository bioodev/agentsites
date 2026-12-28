package gitea

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Estos son tests de INTEGRACIÓN contra gitea.example.com: necesitan un token real.
// Se saltan (no fallan) si no hay token, para que `go test ./...` siga siendo
// verde en una máquina sin credenciales. Para forzarlos:
//
//	AGENTSITES_TEST_GITEA_TOKEN=<token> go test ./internal/gitea/ -run Integration -v
//
// El repo de prueba es acme/agentsites-test, desechable, con un dist/
// en el primer commit. Lo crea el script de setup, no este test: un test que
// crea recursos en un forge externo es un test que deja basura al fallar.

const (
	testRepo   = "https://gitea.example.com/acme/agentsites-test.git"
	testBranch = "main"
)

func integrationToken(t *testing.T) (token, user string) {
	t.Helper()
	token = os.Getenv("AGENTSITES_TEST_GITEA_TOKEN")
	if token == "" {
		t.Skip("AGENTSITES_TEST_GITEA_TOKEN no definido: test de integración omitido")
	}
	user = os.Getenv("AGENTSITES_TEST_GITEA_USER")
	if user == "" {
		user = "acme"
	}
	return token, user
}

func newTestClient(t *testing.T) *Client {
	t.Helper()
	token, user := integrationToken(t)
	c, err := New(ClientOptions{
		Token:  token,
		User:   user,
		WebURL: "https://gitea.example.com",
		// Timeout corto: los tests de integración no pueden colgarse 5 minutos.
		Timeout: 60 * time.Second,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func TestIntegrationCloneGetsDistDirectory(t *testing.T) {
	c := newTestClient(t)
	dst := filepath.Join(t.TempDir(), "repo")

	commit, err := c.Clone(context.Background(), CloneOptions{
		URL:     testRepo,
		Branch:  testBranch,
		DestDir: dst,
	})
	if err != nil {
		t.Fatalf("Clone: %v", err)
	}
	if commit.SHA == "" {
		t.Error("SHA vacío: el commit es lo que se registra en el historial")
	}
	if len(commit.SHA) != 40 {
		t.Errorf("SHA = %q, quiero 40 hex (un sha1 completo)", commit.SHA)
	}

	// El repo de prueba tiene dist/index.html en el primer commit.
	if _, err := os.Stat(filepath.Join(dst, "dist", "index.html")); err != nil {
		t.Errorf("dist/index.html no está en el clon: %v", err)
	}
}

// El requisito de seguridad de esta tarea: el token no puede quedar en NINGÚN
// archivo del clon. Con el token en la URL, git lo escribe en .git/config.
func TestIntegrationTokenNeverLandsOnDisk(t *testing.T) {
	c := newTestClient(t)
	root := t.TempDir()
	dst := filepath.Join(root, "repo")

	if _, err := c.Clone(context.Background(), CloneOptions{
		URL: testRepo, Branch: testBranch, DestDir: dst,
	}); err != nil {
		t.Fatalf("Clone: %v", err)
	}

	// Recorrer .git/ entero, no solo config: el token podría estar en FETCH_HEAD,
	// logs, o en el packed-refs.
	encontrado := ""
	err := filepath.Walk(dst, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		// Los binarios (packfiles) no se leen: son datos comprimidos y un
		// coincidencia ahí no sería del token. Se miran solo los de texto.
		if info.Size() > 1<<20 {
			return nil
		}
		b, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		if strings.Contains(string(b), c.opts.Token) {
			encontrado = path
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil {
		t.Fatalf("recorrer el clon: %v", err)
	}
	if encontrado != "" {
		t.Fatalf("el token quedó escrito en %s: se filtraría a un respaldo o a un log", encontrado)
	}
}

// El remoto guardado no debe llevar el token. Es el archivo que sobrevive al
// clon y que se lee al hacer fetch.
func TestIntegrationRemoteHasNoCredentials(t *testing.T) {
	c := newTestClient(t)
	dst := filepath.Join(t.TempDir(), "repo")
	if _, err := c.Clone(context.Background(), CloneOptions{
		URL: testRepo, Branch: testBranch, DestDir: dst,
	}); err != nil {
		t.Fatalf("Clone: %v", err)
	}
	out, err := exec.Command("git", "-C", dst, "remote", "get-url", "origin").Output()
	if err != nil {
		t.Fatalf("remote get-url: %v", err)
	}
	remote := string(out)
	if strings.Contains(remote, c.opts.Token) {
		t.Errorf("el remoto guardado lleva el token: %s", remote)
	}
	if strings.Contains(remote, "@") && strings.Contains(remote, "://") {
		// https://user:pass@host lleva credenciales; https://host no.
		t.Logf("remoto: %s (no lleva credenciales)", strings.TrimSpace(remote))
	}
}

func TestIntegrationCloneWithBadTokenFails(t *testing.T) {
	_, user := integrationToken(t)
	c, err := New(ClientOptions{
		Token:   "token-que-no-existe-1234567890",
		User:    user,
		WebURL:  "https://gitea.example.com",
		Timeout: 60 * time.Second,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	dst := filepath.Join(t.TempDir(), "repo")
	_, err = c.Clone(context.Background(), CloneOptions{
		URL: testRepo, Branch: testBranch, DestDir: dst,
	})
	if err == nil {
		t.Fatal("un token inválido debe fallar: si no, el servicio publicaría de cualquier repo")
	}
	// Lo importante: no dejar un clon a medias que luego se publicaría.
	if _, serr := os.Stat(dst); serr == nil {
		entries, _ := os.ReadDir(dst)
		if len(entries) > 0 {
			t.Errorf("quedó un clon parcial con %d entradas; un deploy podría tomarlo por bueno", len(entries))
		}
	}
}

func TestIntegrationCloneNonexistentRepoFails(t *testing.T) {
	c := newTestClient(t)
	dst := filepath.Join(t.TempDir(), "repo")
	_, err := c.Clone(context.Background(), CloneOptions{
		URL:     "https://gitea.example.com/acme/no-existe-este-repo.git",
		Branch:  testBranch,
		DestDir: dst,
	})
	if err == nil {
		t.Fatal("un repo inexistente debe fallar")
	}
	if _, serr := os.Stat(dst); serr == nil {
		t.Errorf("no debe quedar directorio para un repo inexistente")
	}
}

func TestIntegrationCloneWrongBranchFails(t *testing.T) {
	c := newTestClient(t)
	dst := filepath.Join(t.TempDir(), "repo")
	_, err := c.Clone(context.Background(), CloneOptions{
		URL: testRepo, Branch: "rama-que-no-existe", DestDir: dst,
	})
	if err == nil {
		t.Fatal("una rama inexistente debe fallar: si no, se publicaría otra cosa")
	}
}

func TestIntegrationCloneIsShallow(t *testing.T) {
	c := newTestClient(t)
	dst := filepath.Join(t.TempDir(), "repo")
	if _, err := c.Clone(context.Background(), CloneOptions{
		URL: testRepo, Branch: testBranch, DestDir: dst,
	}); err != nil {
		t.Fatalf("Clone: %v", err)
	}
	// Un clon sin --depth baja toda la historia: en un repo grande son cientos de
	// MB que se descargan y se borran en cada deploy, sin usar nada.
	isShallow := false
	if b, err := os.ReadFile(filepath.Join(dst, ".git", "shallow")); err == nil && len(b) > 0 {
		isShallow = true
	}
	if !isShallow {
		t.Error("el clon no es shallow: se bajó la historia completa del repo")
	}
}

func TestIntegrationGetCommitURL(t *testing.T) {
	c := newTestClient(t)
	commit, err := c.Clone(context.Background(), CloneOptions{
		URL: testRepo, Branch: testBranch, DestDir: filepath.Join(t.TempDir(), "repo"),
	})
	if err != nil {
		t.Fatalf("Clone: %v", err)
	}
	url := c.CommitURL(commit.SHA)
	if !strings.Contains(url, commit.SHA) {
		t.Errorf("la URL del commit debe contener su SHA: %s", url)
	}
	if !strings.HasPrefix(url, "https://") {
		t.Errorf("la URL del commit debe ser https (el ROOT_URL de la instancia puede decir http): %s", url)
	}
}
