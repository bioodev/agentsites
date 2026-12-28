package deploy

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// preparaPrivado devuelve un sitio con clave en la base pero sin marca, como tras
// restaurar el volumen.
func preparaPrivado(t *testing.T) (*AgentSites, PublishOptions) {
	t.Helper()
	ctx := context.Background()
	st, err := openTestStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	id := crearSiteEnBase(ctx, st, "s")
	if err := st.SetSecret(ctx, id, ClaveDeSitio, "hash"); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	escribir(t, src, map[string]string{"index.html": "ok"})
	return New(st, t.TempDir(), Limits{}), PublishOptions{Slug: "s", SiteID: id, SourceDir: src, Trigger: "upload"}
}

func TestPublicarYVolverAtrasReponenLaMarca(t *testing.T) {
	d, o := preparaPrivado(t)
	ctx := context.Background()
	marca := filepath.Join(d.root, "s", marcaPrivado)
	for range 2 {
		if _, err := d.PublishFromDir(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(marca); err != nil {
		t.Fatal("publicar no repuso la marca")
	}
	os.Remove(marca)
	if err := d.Rollback(ctx, "s", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marca); err != nil {
		t.Fatal("volver atrás no repuso la marca")
	}
}

func TestSinMarcaNoSeActivaLaVersion(t *testing.T) {
	d, o := preparaPrivado(t)
	if err := os.MkdirAll(filepath.Join(d.root, "s", marcaPrivado), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := d.PublishFromDir(context.Background(), o); err == nil {
		t.Fatal("publicó un sitio privado sin poder marcarlo")
	}
	if _, err := os.Lstat(filepath.Join(d.root, "s", "current")); !os.IsNotExist(err) {
		t.Fatal("current cambió")
	}
}

func TestNodeModulesSoloSeExcluyeEnLaRaiz(t *testing.T) {
	res, dir := publicarFiltrado(t, nil, map[string]string{
		"index.html": "ok", "node_modules/a.js": "x", "assets/node_modules/icono.ttf": "x",
	})
	if _, err := os.Stat(filepath.Join(dir, "assets/node_modules/icono.ttf")); err != nil {
		t.Error("se omitió un recurso de una exportación web")
	}
	if len(res.Omitidos) != 1 || res.Omitidos[0] != "node_modules/" {
		t.Errorf("omitidos = %q", res.Omitidos)
	}
}

func TestListaDeExclusionRechazaLoQueNoSirve(t *testing.T) {
	for _, mala := range []string{"*", "*.html", "INDEX.*", "!no-esta", "!*.pme"} {
		if _, err := ListaExclusion(mala); err == nil {
			t.Errorf("%q se aceptó", mala)
		}
	}
}
