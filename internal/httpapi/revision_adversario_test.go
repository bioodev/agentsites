package httpapi

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentsites/internal/store"
)

func TestAdversarioRollbackConDeployEnCurso(t *testing.T) {
	s := newTestServerFull(t)
	crearSitioUpload(t, s, "pagina1")
	quiero(t, postUpload(t, s, "pagina1", zipDe(t, map[string]string{"index.html": "x"})), http.StatusCreated)
	site, err := s.store.GetSite(t.Context(), "pagina1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.StartDeployment(t.Context(), store.StartParams{SiteID: site.ID, Slug: site.Slug, Trigger: "upload"}); err != nil {
		t.Fatal(err)
	}
	quiero(t, do(t, s, "POST", "/api/v1/sites/pagina1/rollback", map[string]int{"version": 1}), http.StatusConflict)
}

func TestAdversarioErrorDeClonSinRutas(t *testing.T) {
	raiz := t.TempDir()
	repoLocal(t, raiz, "sitio.git", map[string]string{"index.html": "x"}, nil)
	forja := forjaLocal(t, raiz, "")
	s := servidorConForja(t, forja.URL)
	quiero(t, do(t, s, "POST", "/api/v1/sites", map[string]string{
		"slug": "rama", "source_url": forja.URL + "/sitio.git", "branch": "no-existe", "subdir": "."}), 201)
	d := desplegarComo(t, s, testToken, "rama")
	msg, _ := d["error"].(string)
	if d["status"] != "failed" || strings.Contains(msg, s.cfg.SitesDir) || !strings.Contains(msg, "no-existe") {
		t.Fatalf("deploy = %v %q", d["status"], msg)
	}
}

func TestAdversarioPrefijoDocsYTopeEnElStore(t *testing.T) {
	s := newTestServerFull(t)
	for _, slug := range []string{"docsify", "docs1"} {
		rec := do(t, s, "POST", "/api/v1/sites", map[string]string{"slug": slug, "source_type": "upload"})
		quiero(t, rec, http.StatusBadRequest)
	}
	_, err := s.store.CreateSite(t.Context(), store.NewSiteParams{
		Slug: "gordo", SourceType: "upload", Subdir: "dist", MaxVersions: 21})
	if err == nil {
		t.Fatal("el store aceptó max_versions 21")
	}
}

func TestAdversarioTemporalesHuerfanosSeLimpian(t *testing.T) {
	cfg := testConfig(t.TempDir())
	restos := []string{
		filepath.Join(cfg.SitesDir, ".upload-123"),
		filepath.Join(cfg.SitesDir, "pagina1", ".agentsites", "tmp", "build-1"),
	}
	publicado := filepath.Join(cfg.SitesDir, "pagina1", "v", "1")
	for _, d := range append(restos, publicado) {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s, err := New(cfg, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, d := range restos {
		if _, err := os.Stat(d); !os.IsNotExist(err) {
			t.Errorf("sigue %s", d)
		}
	}
	if _, err := os.Stat(publicado); err != nil {
		t.Errorf("se borró una versión publicada: %v", err)
	}
}
