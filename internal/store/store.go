// Package store es la capa de persistencia de AgentSites sobre SQLite.
//
// Motor: modernc.org/sqlite, un driver en Go puro. La razón de no usar el driver
// oficial (mattn/go-sqlite3) es CGO: obligaría a que la imagen final llevara libc
// y el compilador, y el objetivo es un binario de 7 MB sobre `scratch`.
//
// PRAGMA en cada conexión: WAL (lectores y escritor no se bloquean) y
// foreign_keys=ON. El segundo no viene por defecto en SQLite: sin él, las claves
// foráneas son decorativas y `ON DELETE SET NULL` no ocurre nunca.
package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schema string

// Errores del store. Los handlers los traducen a códigos HTTP, así que conviene
// que sean distinguibles con errors.Is y no dependan del texto.
var (
	ErrNotFound  = errors.New("no encontrado")
	ErrSlugTaken = errors.New("el slug ya existe")
	ErrInvalid   = errors.New("dato inválido")
)

// Store envuelve la base. No es seguro para uso concurrente sobre el mismo *sql.DB
// solo si se comparte el mismo esquema; *sql.DB sí lo es, y por eso se guarda el
// *sql.DB y no un *sql.Tx.
type Store struct {
	db *sql.DB
}

// Open abre (o crea) la base en path, aplica el esquema y devuelve el store.
// Crear los directorios que falten es parte del contrato: en el compose el volumen
// `/data` puede no existir todavía en el primer arranque.
func Open(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("abrir base: %w", err)
	}
	// SQLite con un escritor: un connection pool grande solo añade contención.
	// WAL permite lectores concurrentes, y el servicio escribe poco.
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(time.Hour)

	if err := ensureDir(path); err != nil {
		db.Close()
		return nil, err
	}
	if err := db.PingContext(context.Background()); err != nil {
		db.Close()
		return nil, fmt.Errorf("conectar con la base: %w", err)
	}
	if _, err := db.ExecContext(context.Background(), schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("aplicar esquema: %w", err)
	}
	if err := migrar(context.Background(), db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrar la base: %w", err)
	}
	return &Store{db: db}, nil
}

// Close cierra la base. Ejecutar Checkpoint antes deja el WAL fusionado en el
// archivo principal: sin esto, un `cp agentsites.db` de una base viva sale vacío
// (todo lo reciente vive en el -wal). Ver la nota de respaldo en el plan.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Ignoro el error del checkpoint: si falla, el cierre debe completarse igual.
	_, _ = s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	return s.db.Close()
}

// DB expone la base para las operaciones que no tienen método propio (prune,
// respaldo, pragmas de diagnóstico). No usar desde fuera del paquete sin motivo.
func (s *Store) DB() *sql.DB { return s.db }

// Ping comprueba que la base responde. Lo usa el healthcheck.
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// Now es la función de reloj, inyectable para que los tests puedan fijar el tiempo
// cuando miden duraciones. Por defecto, la hora real.
var now = func() time.Time { return time.Now().UTC() }

// mkdirAll es una indirección para poder probar ensureDir sin tocar el disco real.
var mkdirAll = func(dir string) error { return os.MkdirAll(dir, 0o755) }

// ensureDir crea el directorio del archivo de base si no existe.
func ensureDir(path string) error {
	idx := strings.LastIndex(path, "/")
	if idx <= 0 {
		return nil // no hay directorio, o es raíz
	}
	dir := path[:idx]
	if err := mkdirAll(dir); err != nil {
		return fmt.Errorf("crear directorio %s: %w", dir, err)
	}
	return nil
}
