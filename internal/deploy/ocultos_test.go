package deploy

import (
	"os"
	"path/filepath"
	"testing"
)

// TestNoPublicaOcultos comprueba que .git, .env y demás archivos ocultos no
// llegan al sitio, salvo .well-known.
func TestNoPublicaOcultos(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	archivos := map[string]bool{ // ruta → debe publicarse
		"index.html": true, ".well-known/security.txt": true,
		".env": false, ".git/config": false, "sub/.secreto": false, ".well-known/.env": false,
	}
	for ruta := range archivos {
		p := filepath.Join(src, ruta)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	d := New(nil, t.TempDir(), Limits{})
	medidoOrigen, err := d.medirOrigen(src, d.limits.MaxSiteBytes)
	if err != nil {
		t.Fatal(err)
	}
	copiado, err := d.copiarMedido(src, dst)
	if err != nil {
		t.Fatal(err)
	}
	if medidoOrigen.files != 2 || copiado.files != 2 {
		t.Errorf("medidos %d y copiados %d archivos, quiero 2", medidoOrigen.files, copiado.files)
	}
	for ruta, quiere := range archivos {
		_, err := os.Stat(filepath.Join(dst, ruta))
		if (err == nil) != quiere {
			t.Errorf("%s publicado = %v, quiero %v", ruta, err == nil, quiere)
		}
	}
}
