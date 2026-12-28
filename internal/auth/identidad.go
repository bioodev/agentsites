package auth

import (
	"context"
	"slices"
)

// ActorAdmin es el nombre con el que se registra al administrador.
const ActorAdmin = "admin"

// Identidad es quién hace la petición.
type Identidad struct {
	Nombre string
	// Sitios limita un token de agente a esos slugs; vacío = todos.
	Sitios []string
}

type claveIdentidad struct{}

func identidadDe(ctx context.Context) (Identidad, bool) {
	i, ok := ctx.Value(claveIdentidad{}).(Identidad)
	return i, ok
}

// Actor devuelve el nombre de quien pidió la operación, o "" si no hay token.
func Actor(ctx context.Context) string {
	i, _ := identidadDe(ctx)
	return i.Nombre
}

// PermiteSitio dice si la petición puede operar sobre ese sitio. Sin identidad
// en el contexto responde que no.
func PermiteSitio(ctx context.Context, slug string) bool {
	if EsAdmin(ctx) {
		return true
	}
	i, ok := identidadDe(ctx)
	return ok && (len(i.Sitios) == 0 || slices.Contains(i.Sitios, slug))
}
