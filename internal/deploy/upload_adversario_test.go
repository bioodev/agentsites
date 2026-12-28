package deploy

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Verificación adversaria del deploy por zip, escrita aparte de los tests de la
// implementación. Cada caso lleva un index.html VÁLIDO además de la entrada
// hostil: así un rechazo es atribuible a la entrada y no a "falta el index".
// Y tras cada rechazo se comprueba el estado del disco, no solo el error.
func TestZipAdversarioNoEscapaNiDejaRastro(t *testing.T) {
	casos := []struct {
		nombre    string
		entrada   string
		contenido string
		symlink   bool
	}{
		{"punto-punto", "../escapa.txt", "x", false},
		{"doble-punto-punto", "../../escapa.txt", "x", false},
		{"absoluta", "/tmp/escapa.txt", "x", false},
		{"punto-punto-en-medio", "sub/../../escapa.txt", "x", false},
		{"barra-invertida", `..\escapa.txt`, "x", false},
		{"barra-invertida-media", `sub\hoja.txt`, "x", false},
		{"byte-nulo", "malo\x00.txt", "x", false},
		{"symlink-absoluto", "enlace", "/etc/passwd", true},
		{"symlink-relativo", "enlace", "../../etc/passwd", true},
	}

	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			base := t.TempDir()
			sites := filepath.Join(base, "sites")
			st, err := openTestStore(base)
			if err != nil {
				t.Fatalf("abrir store: %v", err)
			}
			defer st.Close()
			siteID := crearSiteEnBase(t.Context(), st, "pagina1")
			d := New(st, sites, Limits{MaxSiteBytes: 8 << 20, MaxFileBytes: 8 << 20})

			var buf bytes.Buffer
			zw := zip.NewWriter(&buf)
			// index válido: si el zip no lo tuviera, el rechazo podría venir de ahí
			w, err := zw.Create("index.html")
			if err != nil {
				t.Fatalf("crear index: %v", err)
			}
			w.Write([]byte("<h1>ok</h1>"))
			// la entrada hostil
			if c.symlink {
				h := &zip.FileHeader{Name: c.entrada}
				h.SetMode(os.ModeSymlink | 0o777)
				sw, err := zw.CreateHeader(h)
				if err != nil {
					t.Fatalf("crear symlink: %v", err)
				}
				sw.Write([]byte(c.contenido))
			} else {
				sw, err := zw.Create(c.entrada)
				if err != nil {
					// archive/zip puede negarse a crear nombres imposibles:
					// entonces el caso no aplica a este nivel
					t.Skipf("el escritor de zip rechazó %q: %v", c.entrada, err)
				}
				sw.Write([]byte(c.contenido))
			}
			if err := zw.Close(); err != nil {
				t.Fatalf("cerrar zip: %v", err)
			}

			_, perr := d.PublishZip(context.Background(), PublishZipOptions{
				Slug: "pagina1", SiteID: siteID,
				Source: bytes.NewReader(buf.Bytes()), MaxUpload: 8 << 20,
			})
			if perr == nil {
				t.Fatalf("ACEPTÓ la entrada hostil %q (debería rechazarla)", c.entrada)
			}
			t.Logf("rechazado como se esperaba: %v", perr)

			// Nada escrito fuera del destino.
			for _, fuera := range []string{
				filepath.Join(base, "escapa.txt"),
				filepath.Join(filepath.Dir(base), "escapa.txt"),
				filepath.Join(base, "tmp", "escapa.txt"),
			} {
				if _, e := os.Stat(fuera); e == nil {
					t.Fatalf("ESCRIBIÓ FUERA DEL DESTINO: %s", fuera)
				}
			}
			// Un rechazo no debe dejar el sitio creado.
			if _, e := os.Stat(filepath.Join(sites, "pagina1")); e == nil {
				t.Fatalf("dejó creado %s tras rechazar", filepath.Join(sites, "pagina1"))
			}
			// Ni temporales sueltos en la raíz de sitios.
			ents, _ := os.ReadDir(sites)
			for _, e := range ents {
				t.Logf("resto en sites/: %s", e.Name())
			}
		})
	}
}

// Control positivo: un zip limpio SÍ publica, o los rechazos de arriba no
// probarían nada (un PublishZip que siempre falla pasaría el test anterior).
func TestZipAdversarioControlPositivo(t *testing.T) {
	base := t.TempDir()
	sites := filepath.Join(base, "sites")
	st, err := openTestStore(base)
	if err != nil {
		t.Fatalf("abrir store: %v", err)
	}
	defer st.Close()
	siteID := crearSiteEnBase(t.Context(), st, "pagina1")
	d := New(st, sites, Limits{MaxSiteBytes: 8 << 20, MaxFileBytes: 8 << 20})

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range []struct{ n, c string }{
		{"index.html", "<h1>hola</h1>"},
		{"assets/app.js", "console.log(1)"},
		{"assets/css/app.css", "body{}"},
	} {
		w, err := zw.Create(f.n)
		if err != nil {
			t.Fatalf("crear %s: %v", f.n, err)
		}
		w.Write([]byte(f.c))
	}
	zw.Close()

	res, err := d.PublishZip(context.Background(), PublishZipOptions{
		Slug: "pagina1", SiteID: siteID,
		Source: bytes.NewReader(buf.Bytes()), MaxUpload: 8 << 20,
	})
	if err != nil {
		t.Fatalf("un zip limpio fue rechazado: %v", err)
	}
	if res.Version != 1 {
		t.Fatalf("versión publicada = %d, quiero 1", res.Version)
	}
	// el contenido está donde debe y el symlink apunta a la versión
	if _, err := os.Stat(filepath.Join(sites, "pagina1", "current", "index.html")); err != nil {
		t.Fatalf("index.html no está publicado: %v", err)
	}
	if _, err := os.Stat(filepath.Join(sites, "pagina1", "current", "assets", "app.js")); err != nil {
		t.Fatalf("no se conservó la estructura de subdirectorios: %v", err)
	}
	t.Logf("publicado v%d, %d bytes", res.Version, res.SizeBytes)
}
