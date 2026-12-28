package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// ErrTokenTaken indica que ya hay un token activo con ese nombre.
var ErrTokenTaken = errors.New("ya existe un token activo con ese nombre")

var nombreToken = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// maxSitiosPorToken acota la restricción de un token.
const maxSitiosPorToken = 100

// nombresReservados son los actores que la auditoría usa para otra cosa.
var nombresReservados = map[string]bool{"admin": true, "webhook": true}

// NombreReservado dice si el nombre se confunde con otro actor de la auditoría.
func NombreReservado(name string) bool { return nombresReservados[name] }

// hashLimitado es como se guarda un token con caducidad o lista de sitios. El
// binario anterior solo busca el SHA-256 del token, así que al volver atrás esos
// tokens dejan de entrar en vez de entrar sin límites. El "\r\n" no puede viajar
// en una cabecera: nadie puede presentar el valor derivado como si fuera un token.
func hashLimitado(hash [32]byte) [32]byte {
	return sha256.Sum256(append([]byte("agentsites-limitado\r\n"), hash[:]...))
}

// APIToken es un token de agente, sin su valor ni su hash.
type APIToken struct {
	Name      string
	CreatedAt time.Time
	RevokedAt *time.Time
	ExpiresAt *time.Time // nil = no caduca
	Sites     []string   // vacío = todos los sitios
}

// NewToken son los datos de alta de un token.
type NewToken struct {
	Name      string
	Hash      [32]byte
	ExpiresAt *time.Time
	Sites     []string
}

// CreateToken guarda el hash de un token sin caducidad ni restricción.
func (s *Store) CreateToken(ctx context.Context, name string, hash [32]byte) error {
	return s.CreateTokenCon(ctx, NewToken{Name: name, Hash: hash})
}

// CreateTokenCon guarda el hash de un token nuevo con su caducidad y sus sitios.
func (s *Store) CreateTokenCon(ctx context.Context, n NewToken) error {
	if !nombreToken.MatchString(n.Name) {
		return fmt.Errorf("%w: el nombre va en minúsculas, números y guiones, hasta 40", ErrInvalid)
	}
	if nombresReservados[n.Name] {
		return fmt.Errorf("%w: el nombre %q está reservado", ErrInvalid, n.Name)
	}
	if len(n.Sites) > maxSitiosPorToken {
		return fmt.Errorf("%w: un token admite hasta %d sitios", ErrInvalid, maxSitiosPorToken)
	}
	for _, slug := range n.Sites {
		if err := validateSlug(slug); err != nil {
			return err
		}
	}
	var caduca, sitios *string
	if n.ExpiresAt != nil {
		// En UTC, para que la comparación de texto en SQL sea cronológica.
		utc := n.ExpiresAt.UTC()
		// Con más de cuatro cifras no se puede volver a leer y rompería el listado.
		if utc.Year() > 9999 {
			return fmt.Errorf("%w: la caducidad queda fuera de rango", ErrInvalid)
		}
		v := utc.Format(time.RFC3339)
		caduca = &v
	}
	if len(n.Sites) > 0 {
		v := strings.Join(n.Sites, ",")
		sitios = &v
	}
	guardado := n.Hash
	if caduca != nil || sitios != nil {
		guardado = hashLimitado(n.Hash)
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO api_tokens (name, hash, created_at, expires_at, sites) VALUES (?,?,?,?,?)`,
		n.Name, guardado[:], now().Format(time.RFC3339), caduca, sitios)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return ErrTokenTaken
		}
		return fmt.Errorf("crear token: %w", err)
	}
	return nil
}

const tokenSelect = `SELECT name, created_at, revoked_at, expires_at, sites FROM api_tokens`

func scanToken(sc rowScanner) (*APIToken, error) {
	var t APIToken
	var creado string
	var revocado, caduca, sitios sql.NullString
	if err := sc.Scan(&t.Name, &creado, &revocado, &caduca, &sitios); err != nil {
		return nil, err
	}
	var err error
	if t.CreatedAt, err = time.Parse(time.RFC3339, creado); err != nil {
		return nil, fmt.Errorf("fecha de token: %w", err)
	}
	if t.RevokedAt, err = fechaOpcional(revocado); err != nil {
		return nil, fmt.Errorf("fecha de revocación: %w", err)
	}
	if t.ExpiresAt, err = fechaOpcional(caduca); err != nil {
		return nil, fmt.Errorf("fecha de caducidad: %w", err)
	}
	if sitios.Valid && sitios.String != "" {
		t.Sites = strings.Split(sitios.String, ",")
	}
	return &t, nil
}

func fechaOpcional(v sql.NullString) (*time.Time, error) {
	if !v.Valid {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, v.String)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// TokenVigente devuelve el token no revocado ni caducado con ese hash.
func (s *Store) TokenVigente(ctx context.Context, hash [32]byte) (*APIToken, error) {
	// El hash simple solo vale para un token sin límites.
	limitado := hashLimitado(hash)
	t, err := scanToken(s.db.QueryRowContext(ctx,
		tokenSelect+` WHERE ((hash = ? AND expires_at IS NULL AND sites IS NULL) OR hash = ?)
		  AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?)`,
		hash[:], limitado[:], now().UTC().Format(time.RFC3339)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("buscar token: %w", err)
	}
	return t, nil
}

// TokenActivo devuelve el nombre del token vigente con ese hash.
func (s *Store) TokenActivo(ctx context.Context, hash [32]byte) (string, error) {
	t, err := s.TokenVigente(ctx, hash)
	if err != nil {
		return "", err
	}
	return t.Name, nil
}

// ListTokens devuelve todos los tokens, también los revocados y caducados.
func (s *Store) ListTokens(ctx context.Context) ([]APIToken, error) {
	rows, err := s.db.QueryContext(ctx, tokenSelect+` ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("listar tokens: %w", err)
	}
	defer rows.Close()

	out := []APIToken{}
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, fmt.Errorf("leer token: %w", err)
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

// RevokeToken anula el token activo con ese nombre.
func (s *Store) RevokeToken(ctx context.Context, name string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE api_tokens SET revoked_at = ? WHERE name = ? AND revoked_at IS NULL`,
		now().Format(time.RFC3339), name)
	if err != nil {
		return fmt.Errorf("revocar token: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("revocar token: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
