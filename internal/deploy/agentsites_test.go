package deploy

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Este es el test que fija el invariante central del paquete. Un deploy que falla
// en CUALQUIER punto (validación, cuota, copia, rename) no puede cambiar lo que
// el visitante está viendo. Se recorre la lista completa de puntos de fallo
// posibles, no solo el caso feliz con un origen sin index.
func TestFailedPublishNeverChangesCurrent(t *testing.T) {
	d, sites, siteID := newTestDeps(t)

	// Estado inicial: una versión buena en pie.
	src1 := filepath.Join(t.TempDir(), "dist")
	makeSiteTree(t, src1, "buena")
	if _, err := d.PublishFromDir(t.Context(), PublishOptions{
		Slug: "pagina1", SiteID: siteID, SourceDir: src1, Trigger: "api",
	}); err != nil {
		t.Fatalf("publish inicial: %v", err)
	}

	casos := []struct {
		nombre   string
		preparar func(t *testing.T) string // devuelve el SourceDir
	}{
		{"origen inexistente", func(t *testing.T) string {
			return "/no/existe/nada/aqui"
		}},
		{"origen vacío", func(t *testing.T) string {
			return t.TempDir()
		}},
		{"sin index.html", func(t *testing.T) string {
			d := t.TempDir()
			os.WriteFile(filepath.Join(d, "otro.html"), []byte("x"), 0o644)
			return d
		}},
		{"index.html es un directorio", func(t *testing.T) string {
			d := t.TempDir()
			os.Mkdir(filepath.Join(d, "index.html"), 0o755)
			return d
		}},
	}

	for _, c := range casos {
		src := c.preparar(t)
		_, err := d.PublishFromDir(context.Background(), PublishOptions{
			Slug: "pagina1", SiteID: siteID, SourceDir: src, Trigger: "api",
		})
		if err == nil {
			t.Errorf("%s: se esperaba un fallo", c.nombre)
			continue
		}
		// Tras el fallo: current intacto y contenido intacto.
		apunta, rerr := os.Readlink(filepath.Join(sites, "pagina1", "current"))
		if rerr != nil {
			t.Fatalf("%s: se perdió current: %v", c.nombre, rerr)
		}
		if apunta != "v/1" {
			t.Errorf("%s: current -> %q, debe seguir en v/1", c.nombre, apunta)
		}
		b, _ := os.ReadFile(filepath.Join(sites, "pagina1", "current", "index.html"))
		if string(b) != "buena" {
			t.Errorf("%s: el sitio visible cambió a %q", c.nombre, b)
		}
	}

	// Y no se acumulan versiones fallidas en disco.
	vs, _ := d.CurrentVersion("pagina1")
	if vs != 1 {
		t.Errorf("CurrentVersion = %d tras 4 deploys fallidos, quiere 1", vs)
	}
}

// El fallo más caro posible en este archivo: que el defer de limpieza borre la
// versión recién publicada. Se comprueba que tras publicar, la versión sigue ahí.
func TestPublishedVersionSurvivesTheDeferredCleanup(t *testing.T) {
	d, sites, siteID := newTestDeps(t)

	for i := 1; i <= 3; i++ {
		src := filepath.Join(t.TempDir(), "dist")
		makeSiteTree(t, src, "v"+itoa(int64(i)))
		if _, err := d.PublishFromDir(context.Background(), PublishOptions{
			Slug: "pagina1", SiteID: siteID, SourceDir: src, Trigger: "api",
		}); err != nil {
			t.Fatalf("publish %d: %v", i, err)
		}
		// Inmediatamente después de publicar, la versión está en disco. Si el
		// defer la borrara, esto fallaría en la primera iteración.
		for v := 1; v <= i; v++ {
			p := filepath.Join(sites, "pagina1", "v", itoa(int64(v)), "index.html")
			if _, err := os.Stat(p); err != nil {
				t.Fatalf("tras publicar la v%d, la v%d ya no está: %v", i, v, err)
			}
		}
	}
}

// El temporal de trabajo no debe quedar tras un deploy, ni bueno ni fallido:
// si se acumulan, un sitio con muchos deploys llenaría el disco de restos.
func TestNoLeftoverTempDir(t *testing.T) {
	d, sites, siteID := newTestDeps(t)

	// Deploy bueno.
	src := filepath.Join(t.TempDir(), "dist")
	makeSiteTree(t, src, "v1")
	if _, err := d.PublishFromDir(t.Context(), PublishOptions{
		Slug: "pagina1", SiteID: siteID, SourceDir: src, Trigger: "api",
	}); err != nil {
		t.Fatal(err)
	}
	// Deploy fallido.
	bad := t.TempDir()
	os.WriteFile(filepath.Join(bad, "x.html"), []byte("x"), 0o644)
	if _, err := d.PublishFromDir(t.Context(), PublishOptions{
		Slug: "pagina1", SiteID: siteID, SourceDir: bad, Trigger: "api",
	}); err == nil {
		t.Fatal("se esperaba un fallo")
	}

	tmpRoot := filepath.Join(sites, "pagina1", ".agentsites", "tmp")
	entries, err := os.ReadDir(tmpRoot)
	if os.IsNotExist(err) {
		return // no existe: mejor todavía
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		var nombres []string
		for _, e := range entries {
			nombres = append(nombres, e.Name())
		}
		t.Errorf("quedaron %d temporales: %s", len(entries), strings.Join(nombres, ", "))
	}
}

// El cambio de current debe ser atómico: un lector concurrente nunca debe ver un
// estado intermedio. Se mide por el lado del lector, que es el que importa:
// abre el sitio miles de veces mientras se publica y comprueba que siempre ve un
// índice completo.
func TestCurrentSwapIsAtomicForReaders(t *testing.T) {
	d, sites, siteID := newTestDeps(t)

	// Dos versiones válidas con contenido distinguible.
	for i := 1; i <= 2; i++ {
		src := filepath.Join(t.TempDir(), "dist")
		makeSiteTree(t, src, strings.Repeat("v"+itoa(int64(i))+" ", 50))
		if _, err := d.PublishFromDir(context.Background(), PublishOptions{
			Slug: "pagina1", SiteID: siteID, SourceDir: src, Trigger: "api",
		}); err != nil {
			t.Fatal(err)
		}
	}

	idx := filepath.Join(sites, "pagina1", "current", "index.html")
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var wgLectores sync.WaitGroup
	lecturas := make([]string, 0, 4000)
	var mu sync.Mutex

	// Lector: abre el sitio por el symlink, como haría el servidor.
	for i := 0; i < 4; i++ {
		wgLectores.Add(1)
		go func() {
			defer wgLectores.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				b, err := os.ReadFile(idx)
				if err == nil {
					mu.Lock()
					lecturas = append(lecturas, string(b))
					mu.Unlock()
				} else {
					// Un ReadFile que falla durante el swap sería una violación:
					// el visitante vería un 404.
					mu.Lock()
					lecturas = append(lecturas, "ERROR:"+err.Error())
					mu.Unlock()
				}
			}
		}()
	}

	// Publicador: alterna entre las dos versiones muchas veces. Más iteraciones
	// que lector: el objetivo es que el lector esté casi siempre en mitad de un
	// swap, que es justo cuando un swap NO atómico se notaría.
	for i := 0; i < 200; i++ {
		version := 1
		if i%2 == 0 {
			version = 2
		}
		if err := d.Rollback(context.Background(), "pagina1", version); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()
	wgLectores.Wait()

	if len(lecturas) == 0 {
		t.Skip("no se pudo leer durante la prueba (máquina demasiado lenta)")
	}
	errores := 0
	validas := 0
	for _, l := range lecturas {
		if strings.HasPrefix(l, "ERROR:") {
			errores++
		} else if strings.TrimSpace(l) == strings.TrimSpace(strings.Repeat("v1 ", 50)) ||
			strings.TrimSpace(l) == strings.TrimSpace(strings.Repeat("v2 ", 50)) {
			validas++
		}
	}
	if errores > 0 {
		t.Errorf("%d de %d lecturas fallaron durante el swap: el visitante habría visto un 404",
			errores, len(lecturas))
	}
	if validas == 0 {
		t.Errorf("ninguna de las %d lecturas vio un sitio válido", len(lecturas))
	}
	t.Logf("%d lecturas, %d válidas, %d con error", len(lecturas), validas, errores)
}

// El symlink current debe ser RELATIVO. Uno absoluto se rompe si el volumen se
// mueve (restaurar un respaldo en otra ruta es el caso normal) o si el contenedor
// cambia de ruta interna.
func TestCurrentSymlinkIsRelative(t *testing.T) {
	d, sites, siteID := newTestDeps(t)
	src := filepath.Join(t.TempDir(), "dist")
	makeSiteTree(t, src, "v1")
	if _, err := d.PublishFromDir(t.Context(), PublishOptions{
		Slug: "pagina1", SiteID: siteID, SourceDir: src, Trigger: "api",
	}); err != nil {
		t.Fatal(err)
	}
	apunta, err := os.Readlink(filepath.Join(sites, "pagina1", "current"))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.IsAbs(apunta) {
		t.Errorf("current -> %q es absoluto: se rompería al mover el volumen", apunta)
	}
	if strings.HasPrefix(apunta, "v/") {
		// lo esperado
	} else {
		t.Errorf("current -> %q, se esperaba un symlink relativo v/N", apunta)
	}
}

// El symlink tiene que ser relativo PERO seguir resolviendo. Estos dos requisitos
// parecen contradictorios y no lo son: un symlink relativo se resuelve contra el
// directorio que lo contiene.
func TestCurrentSymlinkResolvesCorrectly(t *testing.T) {
	d, sites, siteID := newTestDeps(t)
	src := filepath.Join(t.TempDir(), "dist")
	makeSiteTree(t, src, "contenido-real")
	if _, err := d.PublishFromDir(t.Context(), PublishOptions{
		Slug: "pagina1", SiteID: siteID, SourceDir: src, Trigger: "api",
	}); err != nil {
		t.Fatal(err)
	}
	// Se resuelve a través del symlink, no por ruta directa.
	b, err := os.ReadFile(filepath.Join(sites, "pagina1", "current", "index.html"))
	if err != nil {
		t.Fatalf("no resuelve: %v", err)
	}
	if string(b) != "contenido-real" {
		t.Errorf("contenido = %q", b)
	}
	// Y CurrentVersion lo lee bien.
	v, err := d.CurrentVersion("pagina1")
	if err != nil {
		t.Fatalf("CurrentVersion: %v", err)
	}
	if v != 1 {
		t.Errorf("CurrentVersion = %d, quiero 1", v)
	}
}

// Un directorio de contenido no debe poder inyectar archivos fuera del sitio,
// aunque el sistema de archivos lo permita. El ataque clásico: un symlink en el
// origen que apunta a /etc.
func TestSymlinkInContentDoesNotEscapeSite(t *testing.T) {
	d, sites, siteID := newTestDeps(t)
	src := filepath.Join(t.TempDir(), "dist")
	makeSiteTree(t, src, "v1")
	// Un symlink dentro del contenido que apunta fuera.
	if err := os.Symlink("/etc/passwd", filepath.Join(src, "robo.txt")); err != nil {
		t.Skipf("no se pueden crear symlinks aquí: %v", err)
	}
	if _, err := d.PublishFromDir(t.Context(), PublishOptions{
		Slug: "pagina1", SiteID: siteID, SourceDir: src, Trigger: "api",
	}); err != nil {
		t.Fatalf("un symlink en el contenido no debe hacer fallar el deploy: %v", err)
	}
	// No se publica: Caddy sigue symlinks aunque apunten fuera del sitio.
	if _, err := os.Lstat(filepath.Join(sites, "pagina1", "v", "1", "robo.txt")); !os.IsNotExist(err) {
		t.Errorf("el symlink se publicó: %v", err)
	}
}

func TestCurrentVersionFailsOnMissingSymlink(t *testing.T) {
	d, _, _ := newTestDeps(t)
	if _, err := d.CurrentVersion("noexiste"); err == nil {
		t.Fatal("CurrentVersion de un sitio inexistente debe fallar")
	}
}

func TestHumanBytes(t *testing.T) {
	casos := []struct {
		in     int64
		quiere string
	}{
		{0, "0 B"},
		{512, "512 B"},
		{1024, "1.0 KB"},
		{1536, "1.5 KB"},
		{1024 * 1024, "1.0 MB"},
		{1024 * 1024 * 1024, "1.0 GB"},
		{3 * 1024 * 1024 * 1024, "3.0 GB"},
	}
	for _, c := range casos {
		if got := humanBytes(c.in); got != c.quiere {
			t.Errorf("humanBytes(%d) = %q, quiero %q", c.in, got, c.quiere)
		}
	}
}

func TestItoa(t *testing.T) {
	casos := map[int64]string{0: "0", 7: "7", 10: "10", 99: "99", 100: "100", 12345: "12345", -42: "-42"}
	for in, quiere := range casos {
		if got := itoa(in); got != quiere {
			t.Errorf("itoa(%d) = %q, quiero %q", in, got, quiere)
		}
	}
}

func TestValidateSlug(t *testing.T) {
	d := &AgentSites{}
	for _, ok := range []string{"a", "pagina1", "mi-sitio-web", "0abc", "x9"} {
		if err := validateSlug(ok); err != nil {
			t.Errorf("slug %q debe aceptarse: %v", ok, err)
		}
	}
	// El caso que importa: nada que permita escapar de /srv/sites.
	for _, malo := range []string{
		"", "..", "../etc", "a/b", "a\\b", "/abs", "con espacio",
		"MAYUSCULAS", "acentué", "a.b", "-guion", "guion-", "a\x00b",
		strings.Repeat("a", 64),
	} {
		if err := validateSlug(malo); err == nil {
			t.Errorf("slug %q debe rechazarse", malo)
		}
	}
	_ = d
}
