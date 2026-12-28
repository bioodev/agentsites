package deploy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"agentsites/internal/store"
)

// marcaPrivado es el archivo que hace que Caddy pida la contraseña del sitio. Va
// en la raíz del sitio, fuera de v/N: lo publicado no puede crearlo ni borrarlo,
// y Caddy no sirve archivos ocultos. Cambiar el nombre exige cambiar el Caddyfile.
const marcaPrivado = ".privado"

// ClaveDeSitio es el tipo con el que se guarda en la base el hash de la
// contraseña de un sitio privado.
const ClaveDeSitio = "password"

// MarcarPrivado crea la marca; vale también para un sitio aún sin publicar.
func (d *AgentSites) MarcarPrivado(slug string) error {
	sitio, err := d.sitioDir(slug)
	if err != nil {
		return err
	}
	if err := crearDir(sitio); err != nil {
		return err
	}
	marca := filepath.Join(sitio, marcaPrivado)
	if err := os.WriteFile(marca, nil, modoArchivo); err != nil {
		return fmt.Errorf("marcar %s como privado: %w", slug, err)
	}
	// Caddy tiene que poder verla aunque la umask sea restrictiva.
	if err := os.Chmod(marca, modoArchivo); err != nil {
		return fmt.Errorf("fijar el modo de la marca de %s: %w", slug, err)
	}
	return nil
}

// QuitarMarcaPrivado borra la marca. No falla si no estaba.
func (d *AgentSites) QuitarMarcaPrivado(slug string) error {
	sitio, err := d.sitioDir(slug)
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(sitio, marcaPrivado)); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("quitar la marca de %s: %w", slug, err)
	}
	return nil
}

// asegurarMarca repone la marca si el sitio tiene contraseña. Se llama antes de
// mover current: ninguna publicación puede dejar abierto un sitio privado, aunque
// la marca se haya perdido. Ante la duda devuelve error y no se publica.
func (d *AgentSites) asegurarMarca(ctx context.Context, siteID int64, slug string) error {
	_, err := d.store.GetSecret(ctx, siteID, ClaveDeSitio)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return d.MarcarPrivado(slug)
}

// ApartarRestosPrivados mueve a .huerfanos la carpeta marcada como privada que
// quedó de un sitio que ya no está en la base, para que uno nuevo con el mismo
// nombre no herede la marca ni vuelva a servir ese contenido. No borra nada.
// Devuelve la carpeta de destino, o "" si no había restos.
func (d *AgentSites) ApartarRestosPrivados(slug string) (string, error) {
	sitio, err := d.sitioDir(slug)
	if err != nil {
		return "", nil // un slug no válido no llega a crear nada
	}
	if _, err := os.Lstat(filepath.Join(sitio, marcaPrivado)); errors.Is(err, os.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	// Oculta: ni Caddy la sirve ni la limpieza del arranque la borra.
	destino := filepath.Join(d.root, ".huerfanos", fmt.Sprintf("%s-%d", slug, d.now().UnixNano()))
	if err := os.MkdirAll(filepath.Dir(destino), 0o700); err != nil {
		return "", fmt.Errorf("crear .huerfanos: %w", err)
	}
	if err := os.Rename(sitio, destino); err != nil {
		return "", fmt.Errorf("apartar los restos de %s: %w", slug, err)
	}
	return destino, nil
}
