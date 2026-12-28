package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Site es un sitio publicado en un path bajo el dominio del servicio.
type Site struct {
	ID           int64     `json:"id"`
	Slug         string    `json:"slug"`
	SourceType   string    `json:"source_type"`
	SourceURL    string    `json:"source_url"`
	SourceBranch string    `json:"source_branch"`
	Subdir       string    `json:"subdir"`
	MaxVersions  int       `json:"max_versions"`
	CreatedAt    time.Time `json:"created_at"`
	CreatedBy    string    `json:"created_by"`
}

// NewSiteParams son los datos de alta. La validación vive en el store, no en los
// handlers: hay tres caminos para crear un sitio (API, webhook, MCP) y la regla
// tiene que ser la misma en los tres.
type NewSiteParams struct {
	Slug         string
	SourceType   string
	SourceURL    string
	SourceBranch string
	Subdir       string
	MaxVersions  int
	CreatedBy    string
}

// sourceTypes es el conjunto cerrado de la v1. Abrirlo sin migrar deja sitios que
// el backend no sabe desplegar.
var sourceTypes = map[string]bool{"gitea": true, "upload": true}

// slugRE es deliberadamente estrecho: el slug es un segmento de URL y un
// nombre de directorio, así que minúsculas ASCII, dígitos y guiones internos.
// La longitud máxima coincide con la de una etiqueta de host, para que en el
// futuro se pueda pasar a subdominio sin migrar nada.
var slugRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

const (
	// minSlugLen = 1. Un slug de un carácter ("x", "0") es un path perfectamente
	// válido y no añade ningún riesgo: la seguridad viene del alfabeto, no del
	// tamaño. Solo se acota el máximo, que sí importa (etiqueta de host, nombre
	// de directorio, longitud de URL).
	minSlugLen = 1
	maxSlugLen = 63
)

// validateSlug comprueba que el slug sea seguro como segmento de URL y como
// nombre de directorio. Rechaza "..", barras y espacios porque cada uno permite
// escapar de /srv/sites/<slug> o romper el enrutado por path.
func validateSlug(slug string) error {
	if len(slug) < minSlugLen {
		return fmt.Errorf("%w: el slug necesita al menos %d caracteres, tiene %d", ErrInvalid, minSlugLen, len(slug))
	}
	if len(slug) > maxSlugLen {
		return fmt.Errorf("%w: el slug no puede pasar de %d caracteres, tiene %d", ErrInvalid, maxSlugLen, len(slug))
	}
	if !slugRE.MatchString(slug) {
		return fmt.Errorf("%w: %q no es un slug válido (solo minúsculas, dígitos y guiones; empieza y acaba en alfanumérico)", ErrInvalid, slug)
	}
	return nil
}

// validateSubdir comprueba la carpeta del repo que se publica. Admite barras
// ("dist/pagina1" es legítimo) pero no puede salirse del árbol del repo ni ser
// absoluta: ambas cosas convertirían un deploy en una escritura fuera del sitio.
// MaxVersionesPorSitio acota el disco que puede ocupar un sitio.
const MaxVersionesPorSitio = 20

// ValidateSubdir es validateSubdir para quien necesita comprobar antes de crear.
func ValidateSubdir(sub string) error { return validateSubdir(sub) }

// slugReservado dice si el nombre choca con una ruta del servicio.
func slugReservado(slug string) bool {
	// "docs*" entero: Caddy envía a la API todo lo que empiece así.
	return slug == "api" || slug == "healthz" || strings.HasPrefix(slug, "docs")
}

func validateSubdir(sub string) error {
	if sub == "" {
		return fmt.Errorf("%w: el subdir no puede estar vacío", ErrInvalid)
	}
	if strings.HasPrefix(sub, "/") {
		return fmt.Errorf("%w: el subdir %q no puede ser absoluto", ErrInvalid, sub)
	}
	// Cada segmento debe ser relativo; si alguno es ".." se sale del repo.
	for _, seg := range strings.Split(sub, "/") {
		if seg == ".." {
			return fmt.Errorf("%w: el subdir %q no puede contener '..'", ErrInvalid, sub)
		}
		if seg != "." && seg != ".well-known" && strings.HasPrefix(seg, ".") {
			return fmt.Errorf("%w: el subdir %q no puede usar carpetas ocultas", ErrInvalid, sub)
		}
	}
	if strings.ContainsAny(sub, "\x00") {
		return fmt.Errorf("%w: el subdir no puede contener bytes nulos", ErrInvalid)
	}
	return nil
}

// validateSource comprueba la fuente. Solo gitea y upload en la v1.
func validateSource(p NewSiteParams) error {
	if !sourceTypes[p.SourceType] {
		return fmt.Errorf("%w: source_type %q no soportado (gitea, upload)", ErrInvalid, p.SourceType)
	}
	if p.SourceType == "gitea" && p.SourceURL == "" {
		return fmt.Errorf("%w: un sitio gitea necesita source_url", ErrInvalid)
	}
	return nil
}

// CreateSite da de alta un sitio. Los defaults se aplican aquí y no en el handler:
// los tres caminos de alta deben producir el mismo sitio con el mismo default.
func (s *Store) CreateSite(ctx context.Context, p NewSiteParams) (*Site, error) {
	if err := validateSlug(p.Slug); err != nil {
		return nil, err
	}
	if slugReservado(p.Slug) {
		return nil, fmt.Errorf("%w: %q está reservado por el servicio", ErrInvalid, p.Slug)
	}
	if err := validateSubdir(p.Subdir); err != nil {
		return nil, err
	}
	if err := validateSource(p); err != nil {
		return nil, err
	}
	if p.SourceBranch == "" {
		p.SourceBranch = "main"
	}
	if p.MaxVersions <= 0 {
		p.MaxVersions = 5
	}
	if p.MaxVersions > MaxVersionesPorSitio {
		return nil, fmt.Errorf("%w: max_versions no puede pasar de %d", ErrInvalid, MaxVersionesPorSitio)
	}
	if p.CreatedBy == "" {
		p.CreatedBy = "api"
	}

	site := &Site{
		Slug:         p.Slug,
		SourceType:   p.SourceType,
		SourceURL:    p.SourceURL,
		SourceBranch: p.SourceBranch,
		Subdir:       p.Subdir,
		MaxVersions:  p.MaxVersions,
		CreatedAt:    now(),
		CreatedBy:    p.CreatedBy,
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO sites (slug, source_type, source_url, source_branch, subdir, max_versions, created_at, created_by)
		 VALUES (?,?,?,?,?,?,?,?)`,
		site.Slug, site.SourceType, site.SourceURL, site.SourceBranch, site.Subdir,
		site.MaxVersions, site.CreatedAt.Format(time.RFC3339), site.CreatedBy)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, fmt.Errorf("%w: %q", ErrSlugTaken, site.Slug)
		}
		return nil, fmt.Errorf("insertar sitio: %w", err)
	}
	site.ID, err = res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("id del sitio: %w", err)
	}
	return site, nil
}

// GetSite devuelve un sitio por slug.
func (s *Store) GetSite(ctx context.Context, slug string) (*Site, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, slug, source_type, COALESCE(source_url,''), source_branch, subdir, max_versions, created_at, created_by
		 FROM sites WHERE slug = ?`, slug)
	site, err := scanSite(row)
	if err != nil {
		return nil, err
	}
	return site, nil
}

// ListSites devuelve todos los sitios, por slug para que la lista sea estable.
func (s *Store) ListSites(ctx context.Context) ([]*Site, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, slug, source_type, COALESCE(source_url,''), source_branch, subdir, max_versions, created_at, created_by
		 FROM sites ORDER BY slug`)
	if err != nil {
		return nil, fmt.Errorf("listar sitios: %w", err)
	}
	defer rows.Close()

	var out []*Site
	for rows.Next() {
		site, err := scanSite(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, site)
	}
	return out, rows.Err()
}

// DeleteSite borra el sitio. Por A2, sus deploys y eventos sobreviven con
// site_id NULL; las versiones sí se borran (CASCADE) porque sin sitio no hay
// nada a lo que volver.
func (s *Store) DeleteSite(ctx context.Context, slug string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM sites WHERE slug = ?`, slug)
	if err != nil {
		return fmt.Errorf("borrar sitio: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("filas afectadas: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("%w: sitio %q", ErrNotFound, slug)
	}
	return nil
}

// SetSecret guarda o reemplaza el secreto de un tipo para un sitio.
func (s *Store) SetSecret(ctx context.Context, siteID int64, kind, secret string) error {
	if secret == "" {
		return fmt.Errorf("%w: el secreto no puede estar vacío", ErrInvalid)
	}
	if kind == "" {
		kind = "webhook"
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sites_secrets (site_id, kind, secret, created_at) VALUES (?,?,?,?)
		 ON CONFLICT(site_id, kind) DO UPDATE SET secret = excluded.secret`,
		siteID, kind, secret, now().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("guardar secreto: %w", err)
	}
	return nil
}

// GetSecret devuelve el secreto de un tipo. NotFound si el sitio no lo tiene.
func (s *Store) GetSecret(ctx context.Context, siteID int64, kind string) (string, error) {
	var sec string
	err := s.db.QueryRowContext(ctx,
		`SELECT secret FROM sites_secrets WHERE site_id = ? AND kind = ?`, siteID, kind).Scan(&sec)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%w: secreto %q del sitio %d", ErrNotFound, kind, siteID)
	}
	if err != nil {
		return "", fmt.Errorf("leer secreto: %w", err)
	}
	return sec, nil
}

// DeleteSecret borra el secreto de un tipo. No falla si no había.
func (s *Store) DeleteSecret(ctx context.Context, siteID int64, kind string) error {
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM sites_secrets WHERE site_id = ? AND kind = ?`, siteID, kind); err != nil {
		return fmt.Errorf("borrar secreto: %w", err)
	}
	return nil
}

// SlugsConSecreto devuelve los sitios que tienen un secreto de ese tipo.
func (s *Store) SlugsConSecreto(ctx context.Context, kind string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT s.slug FROM sites s JOIN sites_secrets k ON k.site_id = s.id
		  WHERE k.kind = ? ORDER BY s.slug`, kind)
	if err != nil {
		return nil, fmt.Errorf("listar sitios con %s: %w", kind, err)
	}
	defer rows.Close()

	var out []string
	for rows.Next() {
		var slug string
		if err := rows.Scan(&slug); err != nil {
			return nil, fmt.Errorf("leer slug: %w", err)
		}
		out = append(out, slug)
	}
	return out, rows.Err()
}

// rowScanner sirve tanto *sql.Row como *sql.Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

func scanSite(sc rowScanner) (*Site, error) {
	var site Site
	var createdAt string
	err := sc.Scan(&site.ID, &site.Slug, &site.SourceType, &site.SourceURL, &site.SourceBranch,
		&site.Subdir, &site.MaxVersions, &createdAt, &site.CreatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("leer sitio: %w", err)
	}
	if site.CreatedAt, err = time.Parse(time.RFC3339, createdAt); err != nil {
		return nil, fmt.Errorf("created_at inválido %q: %w", createdAt, err)
	}
	return &site, nil
}

// isUniqueViolation detecta el error de clave duplicada de SQLite por texto.
// modernc.org/sqlite no exporta un código sentinel, así que se comprueba la
// cadena; es la única opción sin convertir en código de error propio.
func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}
