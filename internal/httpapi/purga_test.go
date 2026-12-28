package httpapi

import (
	"testing"
	"time"

	"agentsites/internal/store"
)

// La purga aplica AGENTSITES_RETENTION: un deploy de hace 200 días desaparece y uno
// reciente se queda. Se espera con sondeo para no depender de un sleep fijo.
func TestIniciarPurgaBorraLoViejo(t *testing.T) {
	s := newTestServerFull(t)
	site, err := s.store.CreateSite(t.Context(), store.NewSiteParams{
		Slug: "pagina1", SourceType: "upload", Subdir: ".", MaxVersions: 5, CreatedBy: "api",
	})
	if err != nil {
		t.Fatalf("CreateSite: %v", err)
	}
	viejo := time.Now().Add(-200 * 24 * time.Hour)
	reciente := time.Now().Add(-1 * time.Hour)

	depViejo, _ := s.store.StartDeployment(t.Context(), store.StartParams{SiteID: site.ID, Slug: site.Slug, Trigger: "api"})
	s.store.FinishDeployment(t.Context(), store.FinishParams{DeploymentID: depViejo.ID, Status: "success", FinishedAt: &viejo})
	depReciente, _ := s.store.StartDeployment(t.Context(), store.StartParams{SiteID: site.ID, Slug: site.Slug, Trigger: "api"})
	s.store.FinishDeployment(t.Context(), store.FinishParams{DeploymentID: depReciente.ID, Status: "success", FinishedAt: &reciente})

	s.IniciarPurga(time.Hour)

	limite := time.Now().Add(2 * time.Second)
	for {
		deps, _ := s.store.ListDeployments(t.Context(), site.Slug)
		if len(deps) == 1 && deps[0].ID == depReciente.ID {
			return
		}
		if time.Now().After(limite) {
			t.Fatalf("tras 2 s quedan %d deploys, quiero solo el reciente", len(deps))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Close debe esperar a la purga y volver enseguida: no puede colgarse con el
// temporizador de una hora.
func TestCloseCancelaLaPurga(t *testing.T) {
	s := newTestServerFull(t)
	s.IniciarPurga(time.Hour)

	inicio := time.Now()
	s.Close()
	if d := time.Since(inicio); d > 2*time.Second {
		t.Errorf("Close tardó %s con la purga activa, quiero menos de 2 s", d)
	}
}
