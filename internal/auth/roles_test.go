package auth

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

const tokenAgente = "agt_agente_0123456789abcdef012345"

type reloj struct{ t time.Time }

func (r *reloj) ahora() time.Time { return r.t }

func conRoles(o Opciones) http.Handler {
	mux := http.NewServeMux()
	ok := func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) }
	mux.HandleFunc("GET /api/v1/sites", ok)
	mux.HandleFunc("GET /admin", SoloAdmin(ok))
	o.Admin = goodToken
	if o.Agente == nil {
		o.Agente = func(_ context.Context, h [32]byte) (*Identidad, error) {
			if h != sha256.Sum256([]byte(tokenAgente)) {
				return nil, nil
			}
			return &Identidad{Nombre: "agente"}, nil
		}
	}
	return Proteger(o, mux)
}

func desde(h http.Handler, ip, token, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	if ip != "" {
		r.Header.Set("CF-Connecting-IP", ip)
	}
	r.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func espera(t *testing.T, rec *httptest.ResponseRecorder, code int) {
	t.Helper()
	if rec.Code != code {
		t.Fatalf("status = %d, quiero %d", rec.Code, code)
	}
}

func TestAgenteEntra(t *testing.T) {
	espera(t, desde(conRoles(Opciones{}), "", tokenAgente, "/api/v1/sites"), 200)
}

func TestAgenteNoPasaSoloAdmin(t *testing.T) {
	espera(t, desde(conRoles(Opciones{}), "", tokenAgente, "/admin"), 403)
}

func TestAdminPasaSoloAdmin(t *testing.T) {
	espera(t, desde(conRoles(Opciones{}), "", goodToken, "/admin"), 200)
}

func fallar(t *testing.T, h http.Handler, ip string, n int) {
	t.Helper()
	for range n {
		espera(t, desde(h, ip, "malo", "/api/v1/sites"), 401)
	}
}

func TestOnceFallosDa429(t *testing.T) {
	r := &reloj{time.Unix(1000, 0)}
	h := conRoles(Opciones{Limite: NuevoLimite(10, time.Minute, r.ahora)})
	fallar(t, h, "1.1.1.1", 10)
	rec := desde(h, "1.1.1.1", "malo", "/api/v1/sites")
	espera(t, rec, 429)
	if rec.Header().Get("Retry-After") == "" {
		t.Error("falta Retry-After")
	}
}

func TestTokenValidoNoSeBloquea(t *testing.T) {
	r := &reloj{time.Unix(1000, 0)}
	h := conRoles(Opciones{Limite: NuevoLimite(10, time.Minute, r.ahora)})
	for range 20 {
		espera(t, desde(h, "1.1.1.1", goodToken, "/api/v1/sites"), 200)
	}
	fallar(t, h, "1.1.1.1", 10)
	espera(t, desde(h, "1.1.1.1", goodToken, "/api/v1/sites"), 200)
}

func TestVentanaSeLibera(t *testing.T) {
	r := &reloj{time.Unix(1000, 0)}
	h := conRoles(Opciones{Limite: NuevoLimite(10, time.Minute, r.ahora)})
	fallar(t, h, "1.1.1.1", 10)
	r.t = r.t.Add(61 * time.Second)
	fallar(t, h, "1.1.1.1", 1)
}

func TestIPDesdeCFConnectingIP(t *testing.T) {
	r := &reloj{time.Unix(1000, 0)}
	h := conRoles(Opciones{Limite: NuevoLimite(10, time.Minute, r.ahora)})
	fallar(t, h, "1.1.1.1", 10)
	fallar(t, h, "2.2.2.2", 1)
}

func TestLimiteAcotado(t *testing.T) {
	r := &reloj{time.Unix(1000, 0)}
	l := NuevoLimite(10, time.Minute, r.ahora)
	for i := range 20000 {
		l.fallo(fmt.Sprint(i))
	}
	if len(l.ips) > 10000 {
		t.Fatalf("entradas = %d", len(l.ips))
	}
}

func TestErrorDelStoreDa500(t *testing.T) {
	h := conRoles(Opciones{Agente: func(context.Context, [32]byte) (*Identidad, error) {
		return nil, errors.New("base caída")
	}})
	espera(t, desde(h, "", "otro", "/api/v1/sites"), 500)
}
