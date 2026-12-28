package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// newTestStore abre un store sobre un directorio temporal. Ningún test toca la base
// real: SQLite en un archivo compartido entre tests produce fallos intermitentes
// que no corresponden a ningún bug.
func newTestStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "agentsites.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// giteaSource son los datos mínimos de un sitio gitea, para que cada test declare
// solo lo que realmente quiere probar (el slug, o el subdir, o el disparador).
func giteaSource() (string, string, string, int) {
	return "gitea", "https://gitea.example.com/OWNER/REPO.git", "main", 5
}

func mustCreate(t *testing.T, s *Store, slug string) *Site {
	t.Helper()
	site, err := s.CreateSite(context.Background(), NewSiteParams{
		Slug:         slug,
		SourceType:   "gitea",
		SourceURL:    "https://gitea.example.com/OWNER/REPO.git",
		SourceBranch: "main",
		Subdir:       "dist",
		MaxVersions:  5,
		CreatedBy:    "api",
	})
	if err != nil {
		t.Fatalf("CreateSite(%s): %v", slug, err)
	}
	return site
}

func TestCreateSiteAppliesDefaults(t *testing.T) {
	s := newTestStore(t)
	site := mustCreate(t, s, "pagina1")

	if site.ID == 0 {
		t.Error("ID no asignado")
	}
	if site.Subdir != "dist" {
		t.Errorf("Subdir = %q, quiero 'dist'", site.Subdir)
	}
	if site.SourceBranch != "main" {
		t.Errorf("SourceBranch = %q, quiero 'main'", site.SourceBranch)
	}
	if site.MaxVersions != 5 {
		t.Errorf("MaxVersions = %d, quiero 5", site.MaxVersions)
	}
	if site.CreatedAt.IsZero() {
		t.Error("CreatedAt no se rellenó")
	}
}

func TestCreateSiteRejectsDuplicateSlug(t *testing.T) {
	s := newTestStore(t)
	mustCreate(t, s, "pagina1")

	st, url, branch, maxV := giteaSource()
	_, err := s.CreateSite(context.Background(), NewSiteParams{
		Slug: "pagina1", SourceType: st, SourceURL: url, SourceBranch: branch,
		Subdir: "dist", MaxVersions: maxV, CreatedBy: "api",
	})
	if !errors.Is(err, ErrSlugTaken) {
		t.Fatalf("err = %v, quiero ErrSlugTaken", err)
	}
}

// El slug es un segmento de URL: si admite ../ ni barras, se escapa del directorio
// de servicio. Es la validación que no puede faltar.
func TestCreateSiteRejectsUnsafeSlug(t *testing.T) {
	s := newTestStore(t)
	casos := []struct {
		slug  string
		razon string
	}{
		{"../etc", "sube en el árbol"},
		{"a/b", "introduce una barra: rompería el enrutado por path"},
		{"app1/pagina1", "dos niveles no están permitidos en la v1"},
		{"", "vacío"},
		{"con espacio", "espacios rompen la URL"},
		{"..", "parent directory"},
		{".", "current directory"},
		{"app\x00evil", "byte nulo"},
		{"ñ", "unicode no ASCII en la URL"},
		{"Mayusculas", "mayúsculas: la URL debe ser estable y minúscula"},
		{"-lider", "no puede empezar por guion"},
		{"app-", "no puede terminar por guion"},
		{"app_2026", "guion bajo no pertenece al alfabeto de una URL"},
		{"app.2026", "punto no pertenece al alfabeto: se normalizaría a otro path"},
		{"app%2f", "porcentaje: puede decodificarse como barra"},
		{strings64(), "64 caracteres, uno más del máximo"},
	}
	for _, c := range casos {
		st, url, branch, maxV := giteaSource()
		_, err := s.CreateSite(context.Background(), NewSiteParams{
			Slug: c.slug, SourceType: st, SourceURL: url, SourceBranch: branch,
			Subdir: "dist", MaxVersions: maxV, CreatedBy: "api",
		})
		if err == nil {
			t.Errorf("slug %q aceptado, pero %s", c.slug, c.razon)
		}
	}
}

func TestCreateSiteAcceptsValidSlug(t *testing.T) {
	s := newTestStore(t)
	for _, slug := range []string{"a1", "pagina1", "app-2026", "x", "0abc", "mi-sitio-web", "0"} {
		st, url, branch, maxV := giteaSource()
		if _, err := s.CreateSite(context.Background(), NewSiteParams{
			Slug: slug, SourceType: st, SourceURL: url, SourceBranch: branch,
			Subdir: "dist", MaxVersions: maxV, CreatedBy: "api",
		}); err != nil {
			t.Errorf("slug %q rechazado: %v", slug, err)
		}
	}
}

// El subdir viene del usuario y decide de dónde se copia. Por eso admite barras
// (un repo puede tener dist/pagina1) pero no puede salirse del árbol.
func TestCreateSiteValidatesSubdir(t *testing.T) {
	s := newTestStore(t)
	n := 0
	// Cada caso usa un slug distinto porque el slug es único en la base: lo que
	// se prueba aquí es el subdir, no el slug (eso lo cubren sus propios tests).
	base := func(sub string) error {
		n++
		st, url, branch, maxV := giteaSource()
		_, err := s.CreateSite(context.Background(), NewSiteParams{
			Slug: fmt.Sprintf("sitio%02d", n), SourceType: st, SourceURL: url, SourceBranch: branch,
			Subdir: sub, MaxVersions: maxV, CreatedBy: "api",
		})
		return err
	}
	for _, ok := range []string{"dist", "public", "build", "dist/pagina1", "a/b/c", "Pagina Inicial"} {
		if err := base(ok); err != nil {
			t.Errorf("subdir %q debe aceptarse: %v", ok, err)
		}
	}
	for _, malo := range []string{"../fuera", "/absoluto", "dist/../../etc", ".."} {
		if err := base(malo); err == nil {
			t.Errorf("subdir %q debe rechazarse: se sale del árbol del repo", malo)
		}
	}
}

func TestCreateSiteRejectsBadSourceType(t *testing.T) {
	s := newTestStore(t)
	for i, st := range []string{"", "github", "http", "GITEA"} {
		_, err := s.CreateSite(context.Background(), NewSiteParams{
			Slug: fmt.Sprintf("sitio%02d", i), SourceType: st, SourceURL: "https://x/y.git",
			Subdir: "dist", MaxVersions: 5, CreatedBy: "api",
		})
		if err == nil {
			t.Errorf("source_type %q debe rechazarse; la v1 solo hace gitea y upload", st)
		}
	}
}

func TestGetSite(t *testing.T) {
	s := newTestStore(t)
	mustCreate(t, s, "pagina1")

	got, err := s.GetSite(context.Background(), "pagina1")
	if err != nil {
		t.Fatalf("GetSite: %v", err)
	}
	if got.Slug != "pagina1" || got.SourceURL == "" {
		t.Errorf("sitio recuperado incompleto: %+v", got)
	}
}

func TestGetSiteNotFound(t *testing.T) {
	s := newTestStore(t)
	_, err := s.GetSite(context.Background(), "noexiste")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, quiero ErrNotFound", err)
	}
}

func TestListSites(t *testing.T) {
	s := newTestStore(t)
	for _, slug := range []string{"a", "b", "c"} {
		mustCreate(t, s, slug)
	}
	sites, err := s.ListSites(context.Background())
	if err != nil {
		t.Fatalf("ListSites: %v", err)
	}
	if len(sites) != 3 {
		t.Fatalf("len = %d, quiero 3", len(sites))
	}
}

func TestListSitesEmpty(t *testing.T) {
	s := newTestStore(t)
	sites, err := s.ListSites(context.Background())
	if err != nil {
		t.Fatalf("una base recién creada no debe dar error: %v", err)
	}
	if len(sites) != 0 {
		t.Errorf("len = %d, quiero 0", len(sites))
	}
}

// A2: borrar un sitio borra sus archivos y versiones, pero el historial de deploys
// y de eventos sobrevive con site_id = NULL. Este es el test que fija esa decisión.
func TestDeleteSiteKeepsDeploymentHistory(t *testing.T) {
	s := newTestStore(t)
	site := mustCreate(t, s, "pagina1")

	dep, err := s.StartDeployment(context.Background(), StartParams{
		SiteID: site.ID, Slug: site.Slug, Trigger: "api",
	})
	if err != nil {
		t.Fatalf("StartDeployment: %v", err)
	}
	if err := s.AddEvent(context.Background(), dep.ID, site.ID, site.Slug, "info", "deploy iniciado"); err != nil {
		t.Fatalf("AddEvent: %v", err)
	}
	if err := s.FinishDeployment(context.Background(), FinishParams{
		DeploymentID: dep.ID, Status: "success", Version: ptr(1), SizeBytes: ptr(int64(1024)),
	}); err != nil {
		t.Fatalf("FinishDeployment: %v", err)
	}

	if err := s.DeleteSite(context.Background(), "pagina1"); err != nil {
		t.Fatalf("DeleteSite: %v", err)
	}

	if _, err := s.GetSite(context.Background(), "pagina1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("el sitio debe desaparecer, err = %v", err)
	}

	deps, err := s.ListDeployments(context.Background(), "pagina1")
	if err != nil {
		t.Fatalf("ListDeployments tras el borrado: %v", err)
	}
	if len(deps) != 1 {
		t.Fatalf("el historial debe sobrevivir al borrado del sitio: len = %d", len(deps))
	}
	if deps[0].Slug != "pagina1" {
		t.Errorf("el slug desnormalizado debe seguir legible, es %q", deps[0].Slug)
	}
	if deps[0].SiteID != nil {
		t.Errorf("site_id debe quedar NULL tras el borrado, es %v", *deps[0].SiteID)
	}
	if deps[0].Version == nil || *deps[0].Version != 1 {
		t.Errorf("los datos del deploy deben seguir intactos: %+v", deps[0])
	}
}

func TestDeleteSiteNotFound(t *testing.T) {
	s := newTestStore(t)
	if err := s.DeleteSite(context.Background(), "noexiste"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, quiero ErrNotFound", err)
	}
}

func TestFinishDeploymentRecordsDuration(t *testing.T) {
	s := newTestStore(t)
	site := mustCreate(t, s, "pagina1")
	dep, err := s.StartDeployment(context.Background(), StartParams{
		SiteID: site.ID, Slug: site.Slug, Trigger: "webhook",
	})
	if err != nil {
		t.Fatalf("StartDeployment: %v", err)
	}
	if err := s.FinishDeployment(context.Background(), FinishParams{
		DeploymentID: dep.ID, Status: "success", Version: ptr(1), SizeBytes: ptr(int64(2048)), CommitSHA: ptr("abc123"),
	}); err != nil {
		t.Fatalf("FinishDeployment: %v", err)
	}
	got, err := s.GetDeployment(context.Background(), dep.ID)
	if err != nil {
		t.Fatalf("GetDeployment: %v", err)
	}
	if got.Status != "success" {
		t.Errorf("Status = %q, quiero success", got.Status)
	}
	if got.SizeBytes == nil || *got.SizeBytes != 2048 {
		t.Errorf("SizeBytes = %v, quiero 2048", got.SizeBytes)
	}
	if got.CommitSHA == nil || *got.CommitSHA != "abc123" {
		t.Errorf("CommitSHA = %v, quiero abc123", got.CommitSHA)
	}
	if got.FinishedAt == nil {
		t.Error("FinishedAt debe rellenarse al terminar")
	}
}

func TestFinishDeploymentRejectsUnknownStatus(t *testing.T) {
	s := newTestStore(t)
	site := mustCreate(t, s, "pagina1")
	dep, _ := s.StartDeployment(context.Background(), StartParams{
		SiteID: site.ID, Slug: site.Slug, Trigger: "api",
	})
	err := s.FinishDeployment(context.Background(), FinishParams{
		DeploymentID: dep.ID, Status: "medio-bien",
	})
	if err == nil {
		t.Fatal("un estado fuera del enum debe rechazarse: un estado mal escrito rompe las consultas de la UI")
	}
}

func TestFinishDeploymentRecordsError(t *testing.T) {
	s := newTestStore(t)
	site := mustCreate(t, s, "pagina1")
	dep, _ := s.StartDeployment(context.Background(), StartParams{
		SiteID: site.ID, Slug: site.Slug, Trigger: "api",
	})
	msg := "el subdir 'dist' no existe en el repo"
	if err := s.FinishDeployment(context.Background(), FinishParams{
		DeploymentID: dep.ID, Status: "failed", Error: msg,
	}); err != nil {
		t.Fatalf("FinishDeployment: %v", err)
	}
	got, _ := s.GetDeployment(context.Background(), dep.ID)
	if got.Error == nil || *got.Error != msg {
		t.Errorf("el error debe quedar registrado para diagnosing: %v", got.Error)
	}
	if got.Version != nil {
		t.Errorf("un deploy fallido no debe tener versión: %v", *got.Version)
	}
}

func TestAddEventAndListEvents(t *testing.T) {
	s := newTestStore(t)
	site := mustCreate(t, s, "pagina1")
	dep, _ := s.StartDeployment(context.Background(), StartParams{
		SiteID: site.ID, Slug: site.Slug, Trigger: "api",
	})
	for _, m := range []string{"iniciando", "clonando repo", "validando dist/", "publicando"} {
		if err := s.AddEvent(context.Background(), dep.ID, site.ID, site.Slug, "info", m); err != nil {
			t.Fatalf("AddEvent(%q): %v", m, err)
		}
	}
	evs, err := s.ListEvents(context.Background(), dep.ID)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	if len(evs) != 4 {
		t.Fatalf("len = %d, quiero 4", len(evs))
	}
	// El orden importa para leer un log: debe ser el de inserción, no el alfabético.
	for i, want := range []string{"iniciando", "clonando repo", "validando dist/", "publicando"} {
		if evs[i].Message != want {
			t.Errorf("evento %d = %q, quiero %q", i, evs[i].Message, want)
		}
	}
}

func TestListEventsOfSiteIncludesAllDeployments(t *testing.T) {
	s := newTestStore(t)
	site := mustCreate(t, s, "pagina1")
	for i := 0; i < 3; i++ {
		dep, _ := s.StartDeployment(context.Background(), StartParams{
			SiteID: site.ID, Slug: site.Slug, Trigger: "api",
		})
		s.AddEvent(context.Background(), dep.ID, site.ID, site.Slug, "info", "mensaje")
	}
	evs, err := s.ListSiteEvents(context.Background(), "pagina1", 10)
	if err != nil {
		t.Fatalf("ListSiteEvents: %v", err)
	}
	if len(evs) != 3 {
		t.Errorf("len = %d, quiero 3 (uno por deploy)", len(evs))
	}
}

func TestVersionsLifecycle(t *testing.T) {
	s := newTestStore(t)
	site := mustCreate(t, s, "pagina1")

	for v := 1; v <= 3; v++ {
		if err := s.AddVersion(context.Background(), site.ID, v, "v/"+itoa(int64(v)), 1000*int64(v), "sha"+itoa(int64(v))); err != nil {
			t.Fatalf("AddVersion(%d): %v", v, err)
		}
	}
	vs, err := s.ListVersions(context.Background(), site.ID)
	if err != nil {
		t.Fatalf("ListVersions: %v", err)
	}
	if len(vs) != 3 {
		t.Fatalf("len = %d, quiero 3", len(vs))
	}
	// El más reciente primero: es lo que muestra la UI para elegir rollback.
	if vs[0].Version != 3 {
		t.Errorf("la lista debe venir de la más reciente a la más antigua, empieza en %d", vs[0].Version)
	}
}

func TestNextVersionNumber(t *testing.T) {
	s := newTestStore(t)
	site := mustCreate(t, s, "pagina1")

	n, err := s.NextVersion(context.Background(), site.ID)
	if err != nil {
		t.Fatalf("NextVersion: %v", err)
	}
	if n != 1 {
		t.Errorf("un sitio sin versiones empieza en 1, obtuve %d", n)
	}
	s.AddVersion(context.Background(), site.ID, 1, "v/1", 100, "sha1")
	s.AddVersion(context.Background(), site.ID, 2, "v/2", 200, "sha2")
	n, err = s.NextVersion(context.Background(), site.ID)
	if err != nil {
		t.Fatalf("NextVersion: %v", err)
	}
	if n != 3 {
		t.Errorf("NextVersion = %d, quiero 3", n)
	}
}

func TestSecretsRoundtrip(t *testing.T) {
	s := newTestStore(t)
	site := mustCreate(t, s, "pagina1")
	sec := "un-secreto-largo-suficiente"
	if err := s.SetSecret(context.Background(), site.ID, "webhook", sec); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	got, err := s.GetSecret(context.Background(), site.ID, "webhook")
	if err != nil {
		t.Fatalf("GetSecret: %v", err)
	}
	if got != sec {
		t.Errorf("el secreto debe volver tal cual, es %q", got)
	}
}

func TestGetSecretNotFound(t *testing.T) {
	s := newTestStore(t)
	site := mustCreate(t, s, "pagina1")
	if _, err := s.GetSecret(context.Background(), site.ID, "webhook"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, quiero ErrNotFound", err)
	}
}

func TestSetSecretReplacesPrevious(t *testing.T) {
	s := newTestStore(t)
	site := mustCreate(t, s, "pagina1")
	s.SetSecret(context.Background(), site.ID, "webhook", "primero")
	s.SetSecret(context.Background(), site.ID, "webhook", "segundo")
	got, _ := s.GetSecret(context.Background(), site.ID, "webhook")
	if got != "segundo" {
		t.Errorf("rotar el secreto debe reemplazarlo, es %q", got)
	}
}

func TestSetSecretRejectsEmpty(t *testing.T) {
	s := newTestStore(t)
	site := mustCreate(t, s, "pagina1")
	if err := s.SetSecret(context.Background(), site.ID, "webhook", ""); err == nil {
		t.Fatal("un secreto vacío se aceptaría y dejaría un webhook que cualquiera puede firmar")
	}
}

// El store debe seguir funcionando con la base abierta en WAL: es el modo con el
// que va a correr en el compose, y un fallo ahí solo aparece en producción.
func TestOpenIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agentsites.db")
	s1, err := Open(path)
	if err != nil {
		t.Fatalf("primera apertura: %v", err)
	}
	if _, err := s1.CreateSite(context.Background(), NewSiteParams{
		Slug: "pagina1", SourceType: "gitea", SourceURL: "https://gitea.example.com/OWNER/REPO.git",
		Subdir: "dist", MaxVersions: 5, CreatedBy: "api",
	}); err != nil {
		t.Fatalf("CreateSite: %v", err)
	}
	s1.Close()

	// Abrir de nuevo sobre el mismo archivo: el esquema ya existe y no debe fallar.
	s2, err := Open(path)
	if err != nil {
		t.Fatalf("segunda apertura sobre base existente: %v", err)
	}
	defer s2.Close()
	if _, err := s2.GetSite(context.Background(), "pagina1"); err != nil {
		t.Errorf("los datos deben sobrevivir a la reapertura: %v", err)
	}
}

func TestOpenCreatesParentDir(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "no", "existe", "aun", "agentsites.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open debe crear los directorios que falten: %v", err)
	}
	defer s.Close()
}

func TestPruneOldDeployments(t *testing.T) {
	s := newTestStore(t)
	site := mustCreate(t, s, "pagina1")

	viejo := time.Now().Add(-200 * 24 * time.Hour)
	reciente := time.Now().Add(-1 * time.Hour)

	depViejo, _ := s.StartDeployment(context.Background(), StartParams{SiteID: site.ID, Slug: site.Slug, Trigger: "api"})
	s.FinishDeployment(context.Background(), FinishParams{DeploymentID: depViejo.ID, Status: "success", FinishedAt: &viejo})

	depReciente, _ := s.StartDeployment(context.Background(), StartParams{SiteID: site.ID, Slug: site.Slug, Trigger: "api"})
	s.FinishDeployment(context.Background(), FinishParams{DeploymentID: depReciente.ID, Status: "success", FinishedAt: &reciente})

	s.AddEventAt(context.Background(), depViejo.ID, site.ID, site.Slug, "info", "viejo", viejo)

	res, err := s.Prune(context.Background(), 90*24*time.Hour)
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if res.Deployments != 1 {
		t.Errorf("Deployments borrados = %d, quiero 1 (solo el viejo)", res.Deployments)
	}
	if res.Events != 1 {
		t.Errorf("Events borrados = %d, quiero 1", res.Events)
	}

	restantes, _ := s.ListDeployments(context.Background(), "pagina1")
	if len(restantes) != 1 || restantes[0].ID != depReciente.ID {
		t.Errorf("el deploy reciente debe sobrevivir, quedan %d", len(restantes))
	}
	// El prune no debe tocar los sitios: son la fuente de verdad.
	if _, err := s.GetSite(context.Background(), "pagina1"); err != nil {
		t.Errorf("prune no debe borrar sitios: %v", err)
	}
}

func TestPruneKeepsEverythingWhenNothingIsOld(t *testing.T) {
	s := newTestStore(t)
	site := mustCreate(t, s, "pagina1")
	dep, _ := s.StartDeployment(context.Background(), StartParams{SiteID: site.ID, Slug: site.Slug, Trigger: "api"})
	s.FinishDeployment(context.Background(), FinishParams{DeploymentID: dep.ID, Status: "success"})

	res, err := s.Prune(context.Background(), 90*24*time.Hour)
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if res.Deployments != 0 || res.Events != 0 {
		t.Errorf("nada debe borrarse, res = %+v", res)
	}
}

func strings64() string {
	b := make([]byte, 64)
	for i := range b {
		b[i] = 'a'
	}
	return string(b)
}

// ptr es un atajo para los FinishParams, cuyos campos son punteros para poder
// distinguir "sin valor" de "valor cero" (un deploy fallido no tiene versión).
func ptr[T any](v T) *T { return &v }

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var d []byte
	for n > 0 {
		d = append([]byte{byte('0' + n%10)}, d...)
		n /= 10
	}
	return string(d)
}
