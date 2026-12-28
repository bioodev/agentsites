package store

import (
	"context"
	"database/sql"
	"fmt"
)

// columnasNuevas son las agregadas después de la primera versión del esquema.
// `CREATE TABLE IF NOT EXISTS` no toca una tabla existente, así que se agregan
// aparte. Todas anulables y sin valor por defecto: las filas anteriores quedan
// como antes, y un binario viejo sigue funcionando sobre la base migrada. Ese
// binario no sabe de caducidad ni de sitios; por eso los tokens limitados se
// guardan de forma que no los reconozca (ver hashLimitado).
var columnasNuevas = []struct{ tabla, columna, tipo string }{
	{"deployments", "actor", "TEXT"},
	{"api_tokens", "expires_at", "TEXT"},
	{"api_tokens", "sites", "TEXT"}, // slugs separados por coma; nulo = todos
}

// migrar agrega las columnas que falten. Es idempotente.
func migrar(ctx context.Context, db *sql.DB) error {
	for _, c := range columnasNuevas {
		var n int
		if err := db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, c.tabla, c.columna).Scan(&n); err != nil {
			return fmt.Errorf("revisar %s.%s: %w", c.tabla, c.columna, err)
		}
		if n > 0 {
			continue
		}
		// Los identificadores salen de la lista fija de arriba.
		if _, err := db.ExecContext(ctx,
			fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", c.tabla, c.columna, c.tipo)); err != nil {
			return fmt.Errorf("agregar %s.%s: %w", c.tabla, c.columna, err)
		}
	}
	return nil
}
