package auth

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// La IP es la clave del mapa del límite: una cabecera enorme o inventada no puede
// ocupar memoria.
func TestIPDeSoloAceptaDireccionesValidas(t *testing.T) {
	casos := map[string]string{
		"203.0.113.7":                        "203.0.113.7",
		"2001:DB8::1":                        "2001:db8::",
		"fe80::1%" + strings.Repeat("z", 90): "fe80::",
		strings.Repeat("9", 900_000):         "192.0.2.1",
		"prueba-1":                           "192.0.2.1",
		"":                                   "192.0.2.1",
	}
	for cabecera, quiero := range casos {
		r := httptest.NewRequest("GET", "/", nil) // RemoteAddr 192.0.2.1:1234
		if cabecera != "" {
			r.Header.Set("CF-Connecting-IP", cabecera)
		}
		if got := ipDe(r); got != quiero {
			t.Errorf("ipDe(%.20q…) = %.40q, quiero %q", cabecera, got, quiero)
		}
	}
}
