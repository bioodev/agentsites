package deploy

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// comprobarModos verifica que todo lo publicado bajo el sitio sea legible por
// cualquiera: archivos 0644 y directorios 0755. .agentsites queda fuera porque no
// se publica.
func comprobarModos(t *testing.T, sitio string) {
	t.Helper()
	archivos := 0
	err := filepath.WalkDir(sitio, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.Name() == ".agentsites" {
			return fs.SkipDir
		}
		if e.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		quiere := fs.FileMode(0o644)
		if e.IsDir() {
			quiere = 0o755
		} else {
			archivos++
		}
		if got := info.Mode().Perm(); got != quiere {
			t.Errorf("%s con modo %o, quiero %o", p, got, quiere)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("recorrer %s: %v", sitio, err)
	}
	if archivos == 0 {
		t.Fatalf("no se publicó ningún archivo en %s", sitio)
	}
}

// umaskRestrictiva impone una umask que quitaría la lectura a grupo y otros, para
// que los modos publicados no dependan del entorno del proceso.
func umaskRestrictiva(t *testing.T) {
	t.Helper()
	anterior := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(anterior) })
}

func TestPublishZipNormalizaModos(t *testing.T) {
	d, sites, siteID := newTestDeps(t)
	umaskRestrictiva(t)

	zipData := makeZip(t,
		zipEntrada{nombre: "index.html", contenido: "<h1>hola</h1>", mode: 0o600},
		// Sin lectura para el dueño: un proceso sin root no podría copiarlo.
		zipEntrada{nombre: "assets/app.js", contenido: "x", mode: 0o200},
		zipEntrada{nombre: "privado/", mode: os.ModeDir | 0o700},
		zipEntrada{nombre: "privado/run.sh", contenido: "x", mode: 0o755},
	)
	if _, err := d.PublishZip(t.Context(), PublishZipOptions{
		Slug: "pagina1", SiteID: siteID, Source: bytes.NewReader(zipData),
	}); err != nil {
		t.Fatalf("PublishZip: %v", err)
	}
	comprobarModos(t, filepath.Join(sites, "pagina1"))
}

// El flujo de Gitea publica un directorio clonado, con los modos que traiga.
func TestPublishFromDirNormalizaModos(t *testing.T) {
	d, sites, siteID := newTestDeps(t)
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "index.html"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(src, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "sub", "run.sh"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	umaskRestrictiva(t)

	if _, err := d.PublishFromDir(t.Context(), PublishOptions{
		Slug: "pagina1", SiteID: siteID, SourceDir: src,
	}); err != nil {
		t.Fatalf("PublishFromDir: %v", err)
	}
	comprobarModos(t, filepath.Join(sites, "pagina1"))
}
