package deploy

import (
	"archive/zip"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// zipEntrada es una entrada de un zip de prueba. Un nombre acabado en "/" crea
// un directorio.
type zipEntrada struct {
	nombre    string
	contenido string
	mode      os.FileMode
}

// makeZip construye un zip en memoria con las entradas dadas.
func makeZip(t *testing.T, entradas ...zipEntrada) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entradas {
		hdr := &zip.FileHeader{Name: e.nombre, Method: zip.Deflate}
		if e.mode != 0 {
			hdr.SetMode(e.mode)
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatalf("crear entrada %q: %v", e.nombre, err)
		}
		if _, err := w.Write([]byte(e.contenido)); err != nil {
			t.Fatalf("escribir entrada %q: %v", e.nombre, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("cerrar zip: %v", err)
	}
	return buf.Bytes()
}

// Un zip válido con index.html en la raíz se publica como v1 y current apunta a
// ella: es el mismo swap atómico del flujo de Gitea.
func TestPublishZipValid(t *testing.T) {
	d, sites, siteID := newTestDeps(t)

	zipData := makeZip(t,
		zipEntrada{nombre: "index.html", contenido: "<h1>hola</h1>"},
		zipEntrada{nombre: "assets/app.js", contenido: "console.log(1)"},
	)

	res, err := d.PublishZip(t.Context(), PublishZipOptions{
		Slug: "pagina1", SiteID: siteID, Source: bytes.NewReader(zipData),
	})
	if err != nil {
		t.Fatalf("PublishZip: %v", err)
	}
	if res.Version != 1 {
		t.Errorf("Version = %d, quiero 1", res.Version)
	}
	if res.FileCount != 2 {
		t.Errorf("FileCount = %d, quiero 2", res.FileCount)
	}

	// El symlink current apunta a la versión nueva.
	apunta, err := os.Readlink(filepath.Join(sites, "pagina1", "current"))
	if err != nil {
		t.Fatalf("leer current: %v", err)
	}
	if apunta != "v/1" {
		t.Errorf("current -> %q, quiero v/1", apunta)
	}

	// Y el contenido es el del zip, incluido el archivo anidado.
	b, err := os.ReadFile(filepath.Join(sites, "pagina1", "current", "index.html"))
	if err != nil {
		t.Fatalf("el index no está publicado: %v", err)
	}
	if string(b) != "<h1>hola</h1>" {
		t.Errorf("index = %q", b)
	}
	if _, err := os.Stat(filepath.Join(sites, "pagina1", "v", "1", "assets", "app.js")); err != nil {
		t.Errorf("el archivo anidado no se extrajo: %v", err)
	}
	// El .zip spoolado del origen NO puede acabar dentro del sitio publicado.
	if _, err := os.Stat(filepath.Join(sites, "pagina1", "v", "1", "subida.zip")); err == nil {
		t.Error("el zip de origen se coló en el contenido publicado")
	}
}

// Test negativo del zip-slip: cualquier entrada que intente salir del destino se
// rechaza y no se escribe nada fuera de él.
func TestPublishZipRejectsPathTraversal(t *testing.T) {
	d, sites, siteID := newTestDeps(t)

	nombres := []string{
		"../fuera.txt",
		"../../etc/passwd",
		"/etc/passwd",
		"a/../../fuera.txt",
		`..\..\fuera.txt`,
	}
	for _, nombre := range nombres {
		zipData := makeZip(t, zipEntrada{nombre: nombre, contenido: "pwn"})
		_, err := d.PublishZip(t.Context(), PublishZipOptions{
			Slug: "pagina1", SiteID: siteID, Source: bytes.NewReader(zipData),
		})
		if err == nil {
			t.Fatalf("%q aceptado: se escribiría fuera del destino", nombre)
		}
		if !errors.Is(err, ErrUnsafeZip) {
			t.Errorf("%q: err = %v, quiero ErrUnsafeZip", nombre, err)
		}
	}

	// El directorio del sitio no llega a crearse y no queda ningún archivo suelto
	// bajo la raíz de sitios.
	if _, err := os.Stat(filepath.Join(sites, "pagina1")); err == nil {
		t.Error("un zip con traversal no debe crear el directorio del sitio")
	}
	suelto := ""
	filepath.Walk(sites, func(p string, info os.FileInfo, err error) error {
		if err == nil && info != nil && !info.IsDir() && suelto == "" {
			suelto = p
		}
		return nil
	})
	if suelto != "" {
		t.Errorf("se escribió %s fuera del destino", suelto)
	}
}

// Un zip sin index.html en la raíz falla con un error claro y no publica nada.
func TestPublishZipWithoutIndexFails(t *testing.T) {
	d, sites, siteID := newTestDeps(t)
	zipData := makeZip(t,
		zipEntrada{nombre: "otro.html", contenido: "no es un index"},
		zipEntrada{nombre: "sub/index.html", contenido: "index anidado, no raíz"},
	)
	_, err := d.PublishZip(t.Context(), PublishZipOptions{
		Slug: "pagina1", SiteID: siteID, Source: bytes.NewReader(zipData),
	})
	if err == nil {
		t.Fatal("un zip sin index.html en la raíz debe fallar")
	}
	if !errors.Is(err, ErrNoIndex) {
		t.Errorf("err = %v, quiero ErrNoIndex", err)
	}
	if _, err := os.Stat(filepath.Join(sites, "pagina1")); err == nil {
		t.Error("un deploy fallido no debe crear el directorio del sitio")
	}
}

// Un index.html que en realidad es un DIRECTORIO no vale: el chequeo usa Lstat,
// que no sigue el enlace y ve el modo. Un Stat lo dejaría pasar.
func TestPublishZipRejectsIndexAsDirectory(t *testing.T) {
	d, _, siteID := newTestDeps(t)
	zipData := makeZip(t,
		zipEntrada{nombre: "index.html/", mode: os.ModeDir | 0o755},
	)
	_, err := d.PublishZip(t.Context(), PublishZipOptions{
		Slug: "pagina1", SiteID: siteID, Source: bytes.NewReader(zipData),
	})
	if err == nil {
		t.Fatal("index.html como directorio debe rechazarse")
	}
	if !errors.Is(err, ErrNoIndex) {
		t.Errorf("err = %v, quiero ErrNoIndex", err)
	}
}

// Cuota: el zip expande por encima de MaxSiteBytes. Se aborta al medir durante
// la extracción, no después.
func TestPublishZipRejectsOversizedSite(t *testing.T) {
	base := t.TempDir()
	sites := filepath.Join(base, "sites")
	if err := os.MkdirAll(sites, 0o755); err != nil {
		t.Fatal(err)
	}
	st, err := openTestStore(base)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// Cuota de 1 KB: un index de 4 KB descomprimidos la supera.
	d := New(st, sites, Limits{MaxSiteBytes: 1 << 10, MaxFileBytes: 20 << 20})
	siteID := crearSiteEnBase(t.Context(), st, "pagina1")

	zipData := makeZip(t, zipEntrada{nombre: "index.html", contenido: strings.Repeat("x", 4096)})
	_, err = d.PublishZip(t.Context(), PublishZipOptions{
		Slug: "pagina1", SiteID: siteID, Source: bytes.NewReader(zipData),
	})
	if err == nil {
		t.Fatal("un zip que expande por encima de la cuota debe rechazarse")
	}
	if !errors.Is(err, ErrTooLarge) && !errors.Is(err, ErrFileTooLarge) {
		t.Errorf("err = %v, quiero ErrTooLarge o ErrFileTooLarge", err)
	}
	if _, err := os.Stat(filepath.Join(sites, "pagina1")); err == nil {
		t.Error("un deploy rechazado por cuota no debe dejar el directorio del sitio")
	}
}

// El tope del COMPRIMIDO: un zip que se pasa del límite de subida se rechaza
// antes de extraer nada.
func TestPublishZipRejectsOversizedUpload(t *testing.T) {
	d, _, siteID := newTestDeps(t)
	zipData := makeZip(t, zipEntrada{nombre: "index.html", contenido: "x"})
	_, err := d.PublishZip(t.Context(), PublishZipOptions{
		Slug: "pagina1", SiteID: siteID, Source: bytes.NewReader(zipData),
		MaxUpload: int64(len(zipData)) - 1,
	})
	if err == nil {
		t.Fatal("un zip por encima del límite de subida debe rechazarse")
	}
	if !errors.Is(err, ErrUploadTooLarge) {
		t.Errorf("err = %v, quiero ErrUploadTooLarge", err)
	}
}

// Un enlace simbólico dentro del zip es un vector para escribir fuera del árbol
// con una entrada posterior: se rechaza.
func TestPublishZipRejectsSymlinkEntry(t *testing.T) {
	d, _, siteID := newTestDeps(t)
	zipData := makeZip(t,
		zipEntrada{nombre: "index.html", contenido: "ok"},
		zipEntrada{nombre: "enlace", contenido: "/etc/passwd", mode: os.ModeSymlink | 0o777},
	)
	_, err := d.PublishZip(t.Context(), PublishZipOptions{
		Slug: "pagina1", SiteID: siteID, Source: bytes.NewReader(zipData),
	})
	if err == nil {
		t.Fatal("un zip con un symlink debe rechazarse")
	}
	if !errors.Is(err, ErrUnsafeZip) {
		t.Errorf("err = %v, quiero ErrUnsafeZip", err)
	}
}

// Un archivo que no es zip se detecta y no se publica.
func TestPublishZipRejectsGarbage(t *testing.T) {
	d, _, siteID := newTestDeps(t)
	_, err := d.PublishZip(t.Context(), PublishZipOptions{
		Slug: "pagina1", SiteID: siteID, Source: bytes.NewReader([]byte("no soy un zip")),
	})
	if err == nil {
		t.Fatal("un archivo que no es zip debe rechazarse")
	}
	if !errors.Is(err, ErrNotZip) {
		t.Errorf("err = %v, quiero ErrNotZip", err)
	}
}
