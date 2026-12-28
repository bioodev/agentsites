package deploy

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Pruebas adversarias de publicación: ocultos, bombas, cuotas y symlinks.

func zipBytes(t *testing.T, nombres []string, contenido []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, n := range nombres {
		w, err := zw.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(n, "/") {
			continue
		}
		if _, err := w.Write(contenido); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func publicar(t *testing.T, lim Limits, data []byte) (string, PublishResult, error) {
	t.Helper()
	base := t.TempDir()
	st, err := openTestStore(base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	sites := filepath.Join(base, "sites")
	d := New(st, sites, lim)
	res, err := d.PublishZip(t.Context(), PublishZipOptions{
		Slug: "pagina1", SiteID: crearSiteEnBase(t.Context(), st, "pagina1"),
		Source: bytes.NewReader(data), MaxUpload: 64 << 20,
	})
	return sites, res, err
}

func TestAdversarioOcultosNoSePublican(t *testing.T) {
	ocultos := []string{
		".git/config", ".agents/memoria.md", ".claude/settings.local.json", ".env",
		"a/b/.git/HEAD", "a/.claude/x", ".well-known/.claude/x", "./.agents/x",
		"a/../.git/y", "..claude/x", ".GIT/config",
	}
	sites, res, err := publicar(t, Limits{}, zipBytes(t, append(ocultos, "index.html"), []byte("x")))
	if err != nil {
		t.Fatal(err)
	}
	if res.FileCount != 1 {
		t.Errorf("publicados %d archivos, quiero solo el index", res.FileCount)
	}
	_ = filepath.WalkDir(sites, func(p string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() && e.Name() != "index.html" && e.Name() != "current" {
			t.Errorf("quedó en disco: %s", p)
		}
		return nil
	})
}

func TestAdversarioBombaDeCompresion(t *testing.T) {
	data := zipBytes(t, []string{"index.html", "a", "b", "c"}, make([]byte, 1<<20))
	_, _, err := publicar(t, Limits{MaxSiteBytes: 3 << 20, MaxFileBytes: 2 << 20}, data)
	if !errors.Is(err, ErrTooLarge) {
		t.Errorf("cuota del sitio: %v", err)
	}
	_, _, err = publicar(t, Limits{MaxSiteBytes: 8 << 20, MaxFileBytes: 1 << 10}, data)
	if !errors.Is(err, ErrFileTooLarge) {
		t.Errorf("cuota por archivo: %v", err)
	}
}

// La cuota es solo de bytes: miles de archivos vacíos agotan inodos y tiempo.
func TestAdversarioCantidadDeEntradasSinTope(t *testing.T) {
	nombres := []string{"index.html"}
	for i := 0; i < 20000; i++ {
		nombres = append(nombres, fmt.Sprintf("d%d/", i))
	}
	_, _, err := publicar(t, Limits{MaxSiteBytes: 1 << 20, MaxFileBytes: 1 << 20},
		zipBytes(t, nombres, []byte("x")))
	if err == nil {
		t.Error("se aceptó un zip con 20001 entradas: no hay límite de cantidad")
	}
}

// Zips mal formados: deben dar un error tipado (4xx), no un 500.
func TestAdversarioZipIncoherenteDaErrorTipado(t *testing.T) {
	for nombre, entradas := range map[string][]string{
		"archivo y carpeta": {"index.html", "a", "a/b"},
		"nombre enorme":     {"index.html", strings.Repeat("n", 300)},
	} {
		_, _, err := publicar(t, Limits{}, zipBytes(t, entradas, []byte("x")))
		if err != nil && !errors.Is(err, ErrUnsafeZip) && !errors.Is(err, ErrNotZip) {
			t.Errorf("%s: error sin tipo (500 en la API): %v", nombre, err)
		}
	}
}

// El mensaje de error llega al cliente: no debe llevar rutas del servidor.
func TestAdversarioErrorNoFiltraRutas(t *testing.T) {
	sites, _, err := publicar(t, Limits{}, zipBytes(t, []string{"otra.html"}, []byte("x")))
	if err == nil {
		t.Fatal("quiero error")
	}
	if strings.Contains(err.Error(), sites) {
		t.Errorf("el error revela la ruta interna: %v", err)
	}
}

// Defensa en profundidad: PublishFromDir conserva symlinks, también los que
// salen del árbol. Hoy solo lo impide core.symlinks=false al clonar y el rechazo
// en el zip.
func TestAdversarioSymlinkExternoNoSePublica(t *testing.T) {
	base := t.TempDir()
	st, err := openTestStore(base)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	src := t.TempDir()
	secreto := filepath.Join(base, "secreto")
	for p, c := range map[string]string{filepath.Join(src, "index.html"): "x", secreto: "clave"} {
		if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(secreto, filepath.Join(src, "fuga.txt")); err != nil {
		t.Fatal(err)
	}
	sites := filepath.Join(base, "sites")
	d := New(st, sites, Limits{})
	if _, err := d.PublishFromDir(t.Context(), PublishOptions{
		Slug: "pagina1", SiteID: crearSiteEnBase(t.Context(), st, "pagina1"), SourceDir: src,
	}); err != nil {
		return // rechazarlo también es correcto
	}
	if b, err := os.ReadFile(filepath.Join(sites, "pagina1", "current", "fuga.txt")); err == nil {
		t.Errorf("el sitio publicado sirve un archivo externo: %q", b)
	}
}
