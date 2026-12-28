package deploy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// newStore abre un store temporal. El agentsites necesita uno para numerar
// versiones, y en los tests va a disco como en producción.
func newTestDeps(t *testing.T) (*AgentSites, string, int64) {
	t.Helper()
	base := t.TempDir()
	sites := filepath.Join(base, "sites")
	if err := os.MkdirAll(sites, 0o755); err != nil {
		t.Fatal(err)
	}
	st, err := openTestStore(base)
	if err != nil {
		t.Fatalf("abrir store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	d := New(st, sites, Limits{MaxSiteBytes: 100 << 20, MaxFileBytes: 20 << 20})
	siteID := crearSiteEnBase(t.Context(), st, "pagina1")
	return d, sites, siteID
}

// makeSiteTree crea un árbol de origen con un index.html, simulando un repo
// clonado del que se copia el subdir.
func makeSiteTree(t *testing.T, dir, contenido string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(contenido), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPublishFirstVersion(t *testing.T) {
	d, sites, siteID := newTestDeps(t)
	src := filepath.Join(t.TempDir(), "dist")
	makeSiteTree(t, src, "v1")

	res, err := d.PublishFromDir(t.Context(), PublishOptions{
		Slug: "pagina1", SiteID: siteID, SourceDir: src, Trigger: "api",
	})
	if err != nil {
		t.Fatalf("PublishFromDir: %v", err)
	}
	if res.Version != 1 {
		t.Errorf("Version = %d, quiero 1", res.Version)
	}
	if res.SizeBytes <= 0 {
		t.Errorf("SizeBytes = %d, debe medir el sitio", res.SizeBytes)
	}

	// El sitio publicado: /srv/sites/pagina1/v/1/index.html
	want := filepath.Join(sites, "pagina1", "v", "1", "index.html")
	if b, err := os.ReadFile(want); err != nil {
		t.Fatalf("no está en %s: %v", want, err)
	} else if string(b) != "v1" {
		t.Errorf("contenido = %q, quiero v1", b)
	}

	// Y el symlink current apunta a la v1.
	apunta, err := os.Readlink(filepath.Join(sites, "pagina1", "current"))
	if err != nil {
		t.Fatalf("leer current: %v", err)
	}
	if apunta != "v/1" {
		t.Errorf("current -> %q, quiero v/1 (relativo, para sobrevivir a mover el volumen)", apunta)
	}
}

func TestPublishSecondVersionSwapsCurrentAtomically(t *testing.T) {
	d, sites, siteID := newTestDeps(t)

	for i, contenido := range []string{"v1", "v2", "v3"} {
		src := filepath.Join(t.TempDir(), "dist")
		makeSiteTree(t, src, contenido)
		res, err := d.PublishFromDir(t.Context(), PublishOptions{
			Slug: "pagina1", SiteID: siteID, SourceDir: src, Trigger: "api",
		})
		if err != nil {
			t.Fatalf("publish %d: %v", i+1, err)
		}
		if res.Version != i+1 {
			t.Errorf("Version = %d, quiero %d", res.Version, i+1)
		}
	}

	// current apunta a la última, y las tres versiones siguen en disco para
	// poder volver atrás.
	apunta, _ := os.Readlink(filepath.Join(sites, "pagina1", "current"))
	if apunta != "v/3" {
		t.Errorf("current -> %q, quiero v/3", apunta)
	}
	for _, v := range []int{1, 2, 3} {
		if _, err := os.Stat(filepath.Join(sites, "pagina1", "v", itoa(int64(v)), "index.html")); err != nil {
			t.Errorf("la versión %d debe conservarse para rollback: %v", v, err)
		}
	}
	// Y el sitio visible por current es la v3.
	b, err := os.ReadFile(filepath.Join(sites, "pagina1", "current", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "v3" {
		t.Errorf("current sirve %q, quiero v3", b)
	}
}

// El invariante central: un deploy que falla NO cambia lo que se sirve. El sitio
// anterior tiene que seguir en pie.
func TestFailedPublishKeepsCurrentVersion(t *testing.T) {
	d, sites, siteID := newTestDeps(t)

	src1 := filepath.Join(t.TempDir(), "dist")
	makeSiteTree(t, src1, "v1-buena")
	if _, err := d.PublishFromDir(t.Context(), PublishOptions{
		Slug: "pagina1", SiteID: siteID, SourceDir: src1, Trigger: "api",
	}); err != nil {
		t.Fatalf("primer publish: %v", err)
	}

	// Segundo deploy con un origen sin index.html: debe fallar.
	src2 := filepath.Join(t.TempDir(), "dist")
	if err := os.MkdirAll(src2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src2, "otro.html"), []byte("nada"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := d.PublishFromDir(t.Context(), PublishOptions{
		Slug: "pagina1", SiteID: siteID, SourceDir: src2, Trigger: "api",
	})
	if err == nil {
		t.Fatal("un origen sin index.html debe fallar: un sitio sin index no se sirve")
	}

	// current sigue en la v1 y el contenido sigue siendo el bueno.
	apunta, _ := os.Readlink(filepath.Join(sites, "pagina1", "current"))
	if apunta != "v/1" {
		t.Errorf("current -> %q: un deploy fallido NO puede cambiar current", apunta)
	}
	b, _ := os.ReadFile(filepath.Join(sites, "pagina1", "current", "index.html"))
	if string(b) != "v1-buena" {
		t.Errorf("current sirve %q tras el fallo, quiero la v1 buena", b)
	}
	// Y no debe quedar una versión a medias.
	if _, err := os.Stat(filepath.Join(sites, "pagina1", "v", "2")); err == nil {
		t.Error("la v2 fallida no debe quedar en disco")
	}
}

func TestPublishRejectsOversizedSite(t *testing.T) {
	base := t.TempDir()
	sites := filepath.Join(base, "sites")
	os.MkdirAll(sites, 0o755)
	st, err := openTestStore(base)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// Límite de 1 KB: un index de 4 KB lo supera.
	d := New(st, sites, Limits{MaxSiteBytes: 1 << 10, MaxFileBytes: 20 << 20})
	siteID := crearSiteEnBase(t.Context(), st, "pagina1")

	src := filepath.Join(t.TempDir(), "dist")
	makeSiteTree(t, src, strings.Repeat("x", 4096))

	_, err = d.PublishFromDir(t.Context(), PublishOptions{
		Slug: "pagina1", SiteID: siteID, SourceDir: src, Trigger: "api",
	})
	if err == nil {
		t.Fatal("un sitio por encima del límite debe rechazarse")
	}
	if !strings.Contains(err.Error(), "límite") && !strings.Contains(err.Error(), "limite") {
		t.Errorf("el error debe nombrar el límite, dice: %v", err)
	}
	// Y no debe quedar nada publicado.
	if _, err := os.Stat(filepath.Join(sites, "pagina1")); err == nil {
		t.Error("un deploy rechazado no debe crear el directorio del sitio")
	}
}

func TestPublishRejectsOversizedFile(t *testing.T) {
	base := t.TempDir()
	sites := filepath.Join(base, "sites")
	os.MkdirAll(sites, 0o755)
	st, _ := openTestStore(base)
	defer st.Close()
	d := New(st, sites, Limits{MaxSiteBytes: 100 << 20, MaxFileBytes: 1 << 10})
	siteID := crearSiteEnBase(t.Context(), st, "pagina1")

	src := filepath.Join(t.TempDir(), "dist")
	makeSiteTree(t, src, "ok")
	// Un archivo gigante aparte: el total del sitio es pequeño, el archivo no.
	if err := os.WriteFile(filepath.Join(src, "video.mp4"), make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := d.PublishFromDir(t.Context(), PublishOptions{
		Slug: "pagina1", SiteID: siteID, SourceDir: src, Trigger: "api",
	})
	if err == nil {
		t.Fatal("un archivo por encima del límite debe rechazarse aunque el total quepa")
	}
}

// La rotación: max_versions=2 con tres deploys deja la 1 y la 2 (current) y borra la 3
// que es la más antigua. Es lo que hace que el disco no crezca sin límite.
func TestPublishRotatesOldVersions(t *testing.T) {
	base := t.TempDir()
	sites := filepath.Join(base, "sites")
	os.MkdirAll(sites, 0o755)
	st, _ := openTestStore(base)
	defer st.Close()
	d := New(st, sites, Limits{MaxSiteBytes: 100 << 20, MaxFileBytes: 20 << 20})
	d.MaxVersionsDefault = 2
	siteID := crearSiteEnBase(t.Context(), st, "pagina1")

	for i := 1; i <= 4; i++ {
		src := filepath.Join(t.TempDir(), "dist")
		makeSiteTree(t, src, "v"+itoa(int64(i)))
		if _, err := d.PublishFromDir(t.Context(), PublishOptions{
			Slug: "pagina1", SiteID: siteID, SourceDir: src, Trigger: "api",
		}); err != nil {
			t.Fatalf("publish %d: %v", i, err)
		}
	}

	// Quedan las dos últimas: 3 y 4.
	if _, err := os.Stat(filepath.Join(sites, "pagina1", "v", "3")); err != nil {
		t.Errorf("la v3 debe conservarse: %v", err)
	}
	if _, err := os.Stat(filepath.Join(sites, "pagina1", "v", "4")); err != nil {
		t.Errorf("la v4 (actual) debe conservarse: %v", err)
	}
	for _, vieja := range []int{1, 2} {
		if _, err := os.Stat(filepath.Join(sites, "pagina1", "v", itoa(int64(vieja)))); err == nil {
			t.Errorf("la v%d debería haberse borrado por rotación", vieja)
		}
	}
	// La BASE conserva las 4 versiones aunque en disco solo queden 2. Es
	// deliberado: el historial tiene que mostrar que la v2 existió, y el prune
	// de metadatos (Task 13) es quien las borra de la base, no la rotación. Si
	// la rotación borrara filas de la base, un rollback a una versión que se
	// rotó por edad parecería imposible cuando el directorio quizá siga ahí.
	vs, err := st.ListVersions(t.Context(), siteID)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 4 {
		t.Errorf("la base tiene %d versiones, quiero 4 (la rotación borra disco, no historial)", len(vs))
	}
	// Y en la base, la versión más reciente es la 4.
	if vs[0].Version != 4 {
		t.Errorf("la lista debe empezar por la más reciente (4), empieza en %d", vs[0].Version)
	}
}

// El rollback cambia current a una versión existente, sin crear una nueva.
func TestRollback(t *testing.T) {
	d, sites, siteID := newTestDeps(t)
	for i, c := range []string{"v1", "v2", "v3"} {
		src := filepath.Join(t.TempDir(), "dist")
		makeSiteTree(t, src, c)
		if _, err := d.PublishFromDir(t.Context(), PublishOptions{
			Slug: "pagina1", SiteID: siteID, SourceDir: src, Trigger: "api",
		}); err != nil {
			t.Fatalf("publish %d: %v", i+1, err)
		}
	}

	if err := d.Rollback(t.Context(), "pagina1", 1); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	apunta, _ := os.Readlink(filepath.Join(sites, "pagina1", "current"))
	if apunta != "v/1" {
		t.Errorf("current -> %q tras el rollback, quiero v/1", apunta)
	}
	b, _ := os.ReadFile(filepath.Join(sites, "pagina1", "current", "index.html"))
	if string(b) != "v1" {
		t.Errorf("current sirve %q tras el rollback, quiero v1", b)
	}
}

func TestRollbackToNonexistentVersionFails(t *testing.T) {
	d, sites, siteID := newTestDeps(t)
	src := filepath.Join(t.TempDir(), "dist")
	makeSiteTree(t, src, "v1")
	if _, err := d.PublishFromDir(t.Context(), PublishOptions{
		Slug: "pagina1", SiteID: siteID, SourceDir: src, Trigger: "api",
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.Rollback(t.Context(), "pagina1", 99); err == nil {
		t.Fatal("volver a una versión inexistente debe fallar")
	}
	apunta, _ := os.Readlink(filepath.Join(sites, "pagina1", "current"))
	if apunta != "v/1" {
		t.Errorf("un rollback fallido no puede cambiar current: está en %q", apunta)
	}
}

func TestPublishRejectsUnsafeSlug(t *testing.T) {
	d, _, siteID := newTestDeps(t)
	src := filepath.Join(t.TempDir(), "dist")
	makeSiteTree(t, src, "x")
	for _, slug := range []string{"../fuera", "a/b", ""} {
		_, err := d.PublishFromDir(t.Context(), PublishOptions{
			Slug: slug, SiteID: siteID, SourceDir: src, Trigger: "api",
		})
		if err == nil {
			t.Errorf("slug %q aceptado: se escaparía del directorio de sitios", slug)
		}
	}
}

func TestPublishRejectsMissingSource(t *testing.T) {
	d, _, siteID := newTestDeps(t)
	_, err := d.PublishFromDir(t.Context(), PublishOptions{
		Slug: "pagina1", SiteID: siteID, SourceDir: "/no/existe/esta/ruta", Trigger: "api",
	})
	if err == nil {
		t.Fatal("un origen inexistente debe fallar")
	}
}
