package deploy

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Un v/N sin fila en la base (restauración, corte a medias) no debe bloquear el sitio.
func TestAdversarioVersionEnDiscoSinFila(t *testing.T) {
	d, sites, siteID := newTestDeps(t)
	src := filepath.Join(t.TempDir(), "dist")
	makeSiteTree(t, src, "nuevo")
	if err := os.MkdirAll(filepath.Join(sites, "pagina1", "v", "1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sites, "pagina1", "v", "1", "index.html"), []byte("viejo"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := d.PublishFromDir(t.Context(), PublishOptions{Slug: "pagina1", SiteID: siteID, SourceDir: src, Trigger: "api"})
	if err != nil || res.Version != 2 {
		t.Fatalf("versión %d, err %v", res.Version, err)
	}
}

// Pocas entradas muy anidadas crean miles de carpetas.
func TestAdversarioZipMuyAnidado(t *testing.T) {
	_, _, err := publicar(t, Limits{MaxSiteBytes: 1 << 20, MaxFileBytes: 1 << 20},
		zipBytes(t, []string{"index.html", strings.Repeat("a/", 40) + "f"}, []byte("x")))
	if !errors.Is(err, ErrUnsafeZip) {
		t.Fatalf("err = %v", err)
	}
}
