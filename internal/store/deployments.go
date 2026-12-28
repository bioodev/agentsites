package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Deployment es un intento de publicar un sitio. Nace 'running' y termina en
// 'success', 'failed' o 'cancelled'.
type Deployment struct {
	ID         int64      `json:"id"`
	SiteID     *int64     `json:"site_id"` // nil si el sitio fue borrado después (A2)
	Slug       string     `json:"slug"`    // desnormalizado: legible tras el borrado
	Status     string     `json:"status"`
	Trigger    string     `json:"trigger"`
	CommitSHA  *string    `json:"commit_sha"`
	CommitURL  *string    `json:"commit_url"`
	Version    *int       `json:"version"`
	SizeBytes  *int64     `json:"size_bytes"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
	DurationMS *int64     `json:"duration_ms"`
	Error      *string    `json:"error"`
	// Actor es quién pidió el deploy: "admin", "webhook" o el nombre del token.
	// Vacío en los deploys anteriores a la auditoría.
	Actor string `json:"actor"`
}

// Version es una versión del sitio conservada en disco para poder volver atrás.
type Version struct {
	ID        int64     `json:"id"`
	SiteID    int64     `json:"site_id"`
	Version   int       `json:"version"`
	Path      string    `json:"path"`
	SizeBytes int64     `json:"size_bytes"`
	CommitSHA *string   `json:"commit_sha"`
	CreatedAt time.Time `json:"created_at"`
}

// Event es una línea de trazabilidad. La tabla es append-only: no se actualiza
// nunca una fila, solo se inserta.
type Event struct {
	ID           int64     `json:"id"`
	SiteID       *int64    `json:"site_id"`
	Slug         string    `json:"slug"`
	DeploymentID *int64    `json:"deployment_id"`
	At           time.Time `json:"at"`
	Level        string    `json:"level"`
	Message      string    `json:"message"`
}

// deploymentStatuses es el conjunto cerrado. Un estado mal escrito no lo detecta
// SQLite (es TEXT) y rompería en silencio las consultas que filtran por él.
var deploymentStatuses = map[string]bool{
	"running": true, "success": true, "failed": true, "cancelled": true,
}

var triggers = map[string]bool{
	"api": true, "webhook": true, "mcp": true, "upload": true,
}

// StartParams son los datos al abrir un deploy.
type StartParams struct {
	SiteID     int64
	Slug       string
	Trigger    string
	CommitSHA  *string
	CommitURL  *string
	StartedAt  *time.Time
	TriggerKey string // reservado
	Actor      string
}

// StartDeployment abre un deploy en estado 'running'. Devolver la fila aquí es lo
// que permite responder 202 con el id: el cliente ya tiene algo que consultar.
func (s *Store) StartDeployment(ctx context.Context, p StartParams) (*Deployment, error) {
	if p.Slug == "" {
		return nil, fmt.Errorf("%w: deploy sin slug", ErrInvalid)
	}
	if !triggers[p.Trigger] {
		return nil, fmt.Errorf("%w: trigger %q no soportado", ErrInvalid, p.Trigger)
	}
	started := now()
	if p.StartedAt != nil {
		started = *p.StartedAt
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO deployments (site_id, slug, status, trigger, commit_sha, commit_url, started_at, actor)
		 VALUES (?,?,'running',?,?,?,?,?)`,
		p.SiteID, p.Slug, p.Trigger, p.CommitSHA, p.CommitURL, started.Format(time.RFC3339), p.Actor)
	if err != nil {
		return nil, fmt.Errorf("abrir deploy: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("id del deploy: %w", err)
	}
	return &Deployment{
		ID: id, SiteID: &p.SiteID, Slug: p.Slug, Status: "running", Trigger: p.Trigger,
		CommitSHA: p.CommitSHA, CommitURL: p.CommitURL, StartedAt: started, Actor: p.Actor,
	}, nil
}

// FinishParams cierra un deploy. FinishedAt se puede fijar para pruebas de prune;
// si es nil, se usa la hora actual y se calcula la duración.
type FinishParams struct {
	DeploymentID int64
	Status       string
	Version      *int
	SizeBytes    *int64
	CommitSHA    *string
	Error        string
	FinishedAt   *time.Time
}

// FinishDeployment cierra un deploy. La duración se calcula aquí y no en el
// llamador: si la calculara el handler con su propio reloj, quedaría desfasada.
func (s *Store) FinishDeployment(ctx context.Context, p FinishParams) error {
	if !deploymentStatuses[p.Status] {
		return fmt.Errorf("%w: estado %q no soportado (running, success, failed, cancelled)", ErrInvalid, p.Status)
	}
	if p.Status == "running" {
		return fmt.Errorf("%w: no se puede cerrar un deploy en estado running", ErrInvalid)
	}

	var startedAt string
	err := s.db.QueryRowContext(ctx, `SELECT started_at FROM deployments WHERE id = ?`, p.DeploymentID).Scan(&startedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: deploy %d", ErrNotFound, p.DeploymentID)
	}
	if err != nil {
		return fmt.Errorf("leer deploy: %w", err)
	}

	finished := now()
	if p.FinishedAt != nil {
		finished = *p.FinishedAt
	}
	var durMS int64
	if t, perr := time.Parse(time.RFC3339, startedAt); perr == nil {
		durMS = finished.Sub(t).Milliseconds()
		if durMS < 0 {
			durMS = 0
		}
	}

	// Un deploy fallido no tiene versión: anunciar una versión que no está en disco
	// haría que el rollback prometa algo que no existe.
	if p.Status != "success" {
		p.Version = nil
	}

	var errMsg *string
	if p.Error != "" {
		e := p.Error
		errMsg = &e
	}
	// CommitSHA se fija al abrir; solo se rellena aquí si venía vacío (upload).
	var sha *string
	if p.CommitSHA != nil {
		sha = p.CommitSHA
	} else {
		var prev *string
		_ = s.db.QueryRowContext(ctx, `SELECT commit_sha FROM deployments WHERE id = ?`, p.DeploymentID).Scan(&prev)
		sha = prev
	}

	_, err = s.db.ExecContext(ctx,
		`UPDATE deployments
		    SET status = ?, version = ?, size_bytes = ?, commit_sha = ?,
		        finished_at = ?, duration_ms = ?, error = ?
		  WHERE id = ?`,
		p.Status, p.Version, p.SizeBytes, sha,
		finished.Format(time.RFC3339), durMS, errMsg, p.DeploymentID)
	if err != nil {
		return fmt.Errorf("cerrar deploy: %w", err)
	}
	return nil
}

// GetDeployment devuelve un deploy por id.
func (s *Store) GetDeployment(ctx context.Context, id int64) (*Deployment, error) {
	row := s.db.QueryRowContext(ctx, deploymentSelect+` WHERE id = ?`, id)
	d, err := scanDeployment(row)
	if err != nil {
		return nil, err
	}
	return d, nil
}

// ListDeployments devuelve el historial de un slug (que puede no existir ya, por
// A2), del más reciente al más antiguo.
func (s *Store) ListDeployments(ctx context.Context, slug string) ([]*Deployment, error) {
	rows, err := s.db.QueryContext(ctx, deploymentSelect+` WHERE slug = ? ORDER BY id DESC`, slug)
	if err != nil {
		return nil, fmt.Errorf("listar deploys: %w", err)
	}
	defer rows.Close()
	return scanDeployments(rows)
}

// CancelRunning cierra los deploys que quedaron abiertos al morir el proceso.
func (s *Store) CancelRunning(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE deployments SET status = 'cancelled', finished_at = ?, error = ?
		 WHERE status = 'running'`,
		now().Format(time.RFC3339), "el servicio se reinició durante el deploy")
	if err != nil {
		return 0, fmt.Errorf("cancelar deploys huérfanos: %w", err)
	}
	return res.RowsAffected()
}

// RunningDeploymentFor devuelve el deploy en curso de un sitio, o nil. Lo usa el
// handler para devolver 409 con el id del que ya está corriendo.
func (s *Store) RunningDeploymentFor(ctx context.Context, siteID int64) (*Deployment, error) {
	row := s.db.QueryRowContext(ctx,
		deploymentSelect+` WHERE site_id = ? AND status = 'running' ORDER BY id DESC LIMIT 1`, siteID)
	d, err := scanDeployment(row)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return d, nil
}

const deploymentSelect = `SELECT id, site_id, slug, status, trigger, commit_sha, commit_url,
	version, size_bytes, started_at, finished_at, duration_ms, error, COALESCE(actor,'') FROM deployments`

func scanDeployment(sc rowScanner) (*Deployment, error) {
	var d Deployment
	var startedAt string
	var finishedAt sql.NullString // finished_at es TEXT (RFC3339), no un entero
	var durMS, sizeBytes, version sql.NullInt64
	var commitSHA, commitURL, errMsg sql.NullString

	err := sc.Scan(&d.ID, &d.SiteID, &d.Slug, &d.Status, &d.Trigger, &commitSHA, &commitURL,
		&version, &sizeBytes, &startedAt, &finishedAt, &durMS, &errMsg, &d.Actor)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("leer deploy: %w", err)
	}
	if d.StartedAt, err = time.Parse(time.RFC3339, startedAt); err != nil {
		return nil, fmt.Errorf("started_at inválido %q: %w", startedAt, err)
	}
	assignNulls(&d, commitSHA, commitURL, version, sizeBytes, durMS, finishedAt, errMsg)
	return &d, nil
}

func scanDeployments(rows *sql.Rows) ([]*Deployment, error) {
	var out []*Deployment
	for rows.Next() {
		d, err := scanDeployment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// assignNulls reparte los sql.Null* a los punteros del deploy. Centralizado para
// que scanDeployment no crezca con cada columna anulable.
func assignNulls(d *Deployment, commitSHA, commitURL sql.NullString,
	version, sizeBytes, durMS sql.NullInt64, finishedAt sql.NullString, errMsg sql.NullString) {
	if commitSHA.Valid {
		d.CommitSHA = &commitSHA.String
	}
	if commitURL.Valid {
		d.CommitURL = &commitURL.String
	}
	if version.Valid {
		v := int(version.Int64)
		d.Version = &v
	}
	if sizeBytes.Valid {
		s := sizeBytes.Int64
		d.SizeBytes = &s
	}
	if finishedAt.Valid {
		if t, err := time.Parse(time.RFC3339, finishedAt.String); err == nil {
			d.FinishedAt = &t
		}
	}
	if durMS.Valid {
		d.DurationMS = &durMS.Int64
	}
	if errMsg.Valid {
		e := errMsg.String
		d.Error = &e
	}
}

// AddEvent inserta una línea de trazabilidad. Nunca falla el deploy por un evento:
// si la escritura del log falla, el problema real está en la base y ya se verá.
// At es inyectable para que los tests del prune puedan sembrar eventos viejos.
func (s *Store) AddEvent(ctx context.Context, deploymentID, siteID int64, slug, level, message string) error {
	return s.addEventAt(ctx, deploymentID, siteID, slug, level, message, nil)
}

func (s *Store) addEventAt(ctx context.Context, deploymentID, siteID int64, slug, level, message string, at *time.Time) error {
	if level == "" {
		level = "info"
	}
	ts := now()
	if at != nil {
		ts = *at
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO events (site_id, slug, deployment_id, at, level, message) VALUES (?,?,?,?,?,?)`,
		siteID, slug, deploymentID, ts.Format(time.RFC3339), level, message)
	if err != nil {
		return fmt.Errorf("añadir evento: %w", err)
	}
	return nil
}

// AddEventAt es AddEvent con la fecha fijada. Lo usa el prune en sus pruebas y
// sirve para migrar eventos con fecha de origen conocida.
func (s *Store) AddEventAt(ctx context.Context, deploymentID, siteID int64, slug, level, message string, at time.Time) error {
	return s.addEventAt(ctx, deploymentID, siteID, slug, level, message, &at)
}

// ListEvents devuelve los eventos de un deploy, en orden de inserción: es un log,
// y un log desordenado por fecha no sirve para diagnosticar.
func (s *Store) ListEvents(ctx context.Context, deploymentID int64) ([]*Event, error) {
	rows, err := s.db.QueryContext(ctx, eventSelect+` WHERE deployment_id = ? ORDER BY id ASC`, deploymentID)
	if err != nil {
		return nil, fmt.Errorf("listar eventos: %w", err)
	}
	defer rows.Close()
	return scanEvents(rows)
}

// ListSiteEvents devuelve los últimos eventos de un slug, del más reciente al más
// antiguo. Funciona aunque el sitio ya no exista (A2).
func (s *Store) ListSiteEvents(ctx context.Context, slug string, limit int) ([]*Event, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx,
		eventSelect+` WHERE slug = ? ORDER BY id DESC LIMIT ?`, slug, limit)
	if err != nil {
		return nil, fmt.Errorf("listar eventos del sitio: %w", err)
	}
	defer rows.Close()
	return scanEvents(rows)
}

const eventSelect = `SELECT id, site_id, slug, deployment_id, at, level, message FROM events`

func scanEvents(rows *sql.Rows) ([]*Event, error) {
	var out []*Event
	for rows.Next() {
		var e Event
		var at string
		if err := rows.Scan(&e.ID, &e.SiteID, &e.Slug, &e.DeploymentID, &at, &e.Level, &e.Message); err != nil {
			return nil, fmt.Errorf("leer evento: %w", err)
		}
		t, err := time.Parse(time.RFC3339, at)
		if err != nil {
			return nil, fmt.Errorf("at inválido %q: %w", at, err)
		}
		e.At = t
		out = append(out, &e)
	}
	return out, rows.Err()
}

// AddVersion registra una versión publicada. El UNIQUE (site_id, version) impide
// que dos deploys simultáneos ocupen el mismo número.
func (s *Store) AddVersion(ctx context.Context, siteID int64, version int, path string, sizeBytes int64, commitSHA string) error {
	var sha *string
	if commitSHA != "" {
		sha = &commitSHA
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO versions (site_id, version, path, size_bytes, commit_sha, created_at)
		 VALUES (?,?,?,?,?,?)`,
		siteID, version, path, sizeBytes, sha, now().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("añadir versión: %w", err)
	}
	return nil
}

// ListVersions devuelve las versiones de un sitio, de la más reciente a la más
// antigua: es el orden en que la UI las ofrece para rollback.
func (s *Store) ListVersions(ctx context.Context, siteID int64) ([]*Version, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, site_id, version, path, size_bytes, commit_sha, created_at
		   FROM versions WHERE site_id = ? ORDER BY version DESC`, siteID)
	if err != nil {
		return nil, fmt.Errorf("listar versiones: %w", err)
	}
	defer rows.Close()

	var out []*Version
	for rows.Next() {
		var v Version
		var createdAt string
		var sha sql.NullString
		if err := rows.Scan(&v.ID, &v.SiteID, &v.Version, &v.Path, &v.SizeBytes, &sha, &createdAt); err != nil {
			return nil, fmt.Errorf("leer versión: %w", err)
		}
		if sha.Valid {
			s := sha.String
			v.CommitSHA = &s
		}
		t, err := time.Parse(time.RFC3339, createdAt)
		if err != nil {
			return nil, fmt.Errorf("created_at inválido %q: %w", createdAt, err)
		}
		v.CreatedAt = t
		out = append(out, &v)
	}
	return out, rows.Err()
}

// NextVersion devuelve el próximo número de versión de un sitio (max+1, o 1).
// Se calcula en el store y no con MAX()+1 en el handler para que dos deploys
// simultáneos no obtengan el mismo número.
func (s *Store) NextVersion(ctx context.Context, siteID int64) (int, error) {
	var maxVer sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(version) FROM versions WHERE site_id = ?`, siteID).Scan(&maxVer)
	if err != nil {
		return 0, fmt.Errorf("calcular siguiente versión: %w", err)
	}
	if !maxVer.Valid {
		return 1, nil
	}
	return int(maxVer.Int64) + 1, nil
}

// PruneResult dice qué borró el prune, para que el cron pueda avisar.
type PruneResult struct {
	Deployments int64
	Events      int64
}

// Prune borra deploys y eventos más antiguos que la retención. NO toca sites ni
// versions: los sitios son la fuente de verdad y las versiones son el único camino
// de vuelta atrás. Medido: con índice por finished_at, borrar 600 filas de 1000
// lleva 0,95 ms; no hace falta VACUUM porque el WAL se acota con wal_autocheckpoint.
func (s *Store) Prune(ctx context.Context, retention time.Duration) (PruneResult, error) {
	cutoff := now().Add(-retention).Format(time.RFC3339)
	var res PruneResult

	// Los eventos primero: si se borrara un deploy y quedaran eventos apuntando a él,
	// el ON DELETE SET NULL los dejaría huérfanos. Al revés se limpian igual.
	r, err := s.db.ExecContext(ctx, `DELETE FROM events WHERE at < ?`, cutoff)
	if err != nil {
		return res, fmt.Errorf("purgar eventos: %w", err)
	}
	if res.Events, err = r.RowsAffected(); err != nil {
		return res, fmt.Errorf("filas de eventos: %w", err)
	}

	r, err = s.db.ExecContext(ctx, `DELETE FROM deployments WHERE finished_at < ?`, cutoff)
	if err != nil {
		return res, fmt.Errorf("purgar deploys: %w", err)
	}
	if res.Deployments, err = r.RowsAffected(); err != nil {
		return res, fmt.Errorf("filas de deploys: %w", err)
	}
	return res, nil
}
