package deploy

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Se arman por partes para que un escáner de secretos no confunda la prueba.
var (
	pemFalso = "-----BEGIN RSA " + "PRIVATE KEY-----\nAAAA\n"
	awsFalso = "AKIA" + "ABCDEFGHIJKLMNOP"
)

func escribir(t *testing.T, raiz string, archivos map[string]string) {
	t.Helper()
	for rel, contenido := range archivos {
		p := filepath.Join(raiz, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(contenido), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func publicarFiltrado(t *testing.T, excluir []string, archivos map[string]string) (PublishResult, string) {
	t.Helper()
	ctx := context.Background()
	st, err := openTestStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	d := New(st, t.TempDir(), Limits{})
	if excluir != nil {
		d.Excluir = excluir
	}
	src := t.TempDir()
	escribir(t, src, archivos)
	res, err := d.PublishFromDir(ctx, PublishOptions{Slug: "s", SiteID: crearSiteEnBase(ctx, st, "s"), SourceDir: src, Trigger: "upload"})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := d.VersionDir("s", res.Version)
	if err != nil {
		t.Fatal(err)
	}
	return res, dir
}

func TestListaPorDefectoNoPublica(t *testing.T) {
	res, dir := publicarFiltrado(t, nil, map[string]string{
		"index.html": "ok", "server.PEM": "x", "a/tls.key": "x", "id_ed25519": "x",
		"node_modules/p/i.js": "x", "CLAUDE.md": "x", "docs/agents.md": "x",
		"leeme.md": "x", "keys.js": "x",
	})
	for _, rel := range []string{"server.PEM", "a/tls.key", "id_ed25519", "node_modules", "CLAUDE.md", "docs/agents.md"} {
		if _, err := os.Stat(filepath.Join(dir, rel)); !os.IsNotExist(err) {
			t.Errorf("%s se publicó", rel)
		}
	}
	for _, rel := range []string{"index.html", "leeme.md", "keys.js"} {
		if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
			t.Errorf("%s no se publicó", rel)
		}
	}
	quiere := []string{"CLAUDE.md", "a/tls.key", "docs/agents.md", "id_ed25519", "node_modules/", "server.PEM"}
	if got := slices.Sorted(slices.Values(res.Omitidos)); !slices.Equal(got, quiere) {
		t.Errorf("omitidos = %q", got)
	}
	if res.FileCount != 3 {
		t.Errorf("FileCount = %d", res.FileCount)
	}
}

func TestListaDeExclusionConfigurable(t *testing.T) {
	lista, err := ListaExclusion(" *.map , !CLAUDE.md,")
	if err != nil {
		t.Fatal(err)
	}
	res, _ := publicarFiltrado(t, lista, map[string]string{"index.html": "ok", "a.map": "x", "CLAUDE.md": "x", "b.pem": "x"})
	if got := slices.Sorted(slices.Values(res.Omitidos)); !slices.Equal(got, []string{"a.map", "b.pem"}) {
		t.Errorf("omitidos = %q", got)
	}
	for _, mala := range []string{"a/b", "[", "!"} {
		if _, err := ListaExclusion(mala); err == nil {
			t.Errorf("%q se aceptó", mala)
		}
	}
}

func TestAvisoDeSecretosSinElValor(t *testing.T) {
	res, dir := publicarFiltrado(t, nil, map[string]string{
		"index.html": "ok", "config.js": `const k="` + awsFalso + `"`, "nota.txt": pemFalso,
		"limpio.js": "const skeleton = 'sk-loading'",
	})
	if _, err := os.Stat(filepath.Join(dir, "config.js")); err != nil {
		t.Fatal("el aviso no debe bloquear la publicación")
	}
	texto := strings.Join(res.Avisos, "\n")
	for _, quiere := range []string{"config.js", "clave de AWS", "nota.txt", "clave privada"} {
		if !strings.Contains(texto, quiere) {
			t.Errorf("falta %q en %q", quiere, texto)
		}
	}
	if strings.Contains(texto, "limpio.js") || strings.Contains(texto, awsFalso) || strings.Contains(texto, "AAAA") {
		t.Errorf("avisos = %q", texto)
	}
}

func TestNombresEnElLogSinSecretosNiSaltos(t *testing.T) {
	res, _ := publicarFiltrado(t, nil, map[string]string{
		"index.html": "ok", awsFalso + ".txt": awsFalso, "a\nerror: falso.pem": "x",
	})
	texto := strings.Join(append(res.Avisos, res.Omitidos...), "|")
	if strings.Contains(texto, awsFalso) || strings.Contains(texto, "\n") {
		t.Errorf("texto del log = %q", texto)
	}
}
