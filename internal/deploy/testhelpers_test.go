package deploy

import (
	"context"
	"path/filepath"

	"agentsites/internal/store"
)

// openTestStore abre un store en el directorio indicado. Existe para que los
// tests de este paquete no repitan la construcción del store, y para que quede
// un solo sitio donde cambiar si mañana hace falta otra cosa.
func openTestStore(dir string) (*store.Store, error) {
	return store.Open(filepath.Join(dir, "agentsites.db"))
}

// crearSiteEnBase da de alta un sitio en el store y devuelve su id. Los tests que
// publican necesitan un site_id real porque PublishFromDir lo usa para numerar
// versiones y registrarlas.
func crearSiteEnBase(ctx context.Context, st *store.Store, slug string) int64 {
	site, err := st.CreateSite(ctx, store.NewSiteParams{
		Slug:        slug,
		SourceType:  "gitea",
		SourceURL:   "https://gitea.example.com/OWNER/REPO.git",
		Subdir:      "dist",
		MaxVersions: 5,
		CreatedBy:   "api",
	})
	if err != nil {
		panic("crear sitio en la base: " + err.Error())
	}
	return site.ID
}
