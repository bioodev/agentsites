package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Pruebas adversarias del acceso: rutas torcidas, variantes de cabecera y el
// límite de intentos (suplantación, concurrencia y memoria).

func TestAdversarioRutasTorcidasNoSonPublicas(t *testing.T) {
	for _, p := range []string{
		"/api/v1/sites/x%2Fwebhook", "/api/v1/sites/x/webhook/", "/api/v1/sites//webhook",
		"/api/v1/sites/webhook", "/api/v1/sites/x/y/webhook", "/api/v1/tokens/webhook",
		"/API/v1/sites/x/webhook", "/docs/static/../api/v1/sites", "/docs/static/..%2F..%2Fapi",
		"/docs/static/", "//healthz", "/healthz/", "/docs/", "/%2e%2e/api/v1/sites",
		"/api/v1/sites/x/webhook%00", "/api/v1/sites/x/webhook-secret",
	} {
		r := httptest.NewRequest("GET", p, nil)
		if esPublico(r.URL.EscapedPath()) {
			t.Errorf("%q quedó pública", p)
		}
	}
}

func TestAdversarioCabecerasAuthorization(t *testing.T) {
	h := conRoles(Opciones{})
	for i, v := range []string{
		"", "Bearer", "Bearer ", "Basic " + goodToken, "Token " + goodToken,
		"Bearer  " + goodToken, "Bearer " + goodToken + " x", "Bearer " + goodToken + "x",
		"Bearer " + strings.ToUpper(goodToken) + "!", "Bearer " + goodToken[:len(goodToken)-1],
		"Bearer " + goodToken + "\x00", "Bearer " + goodToken + "," + goodToken,
	} {
		r := httptest.NewRequest("GET", "/api/v1/sites", nil)
		r.Header.Set("CF-Connecting-IP", fmt.Sprint(i))
		r.Header.Set("Authorization", v)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code == http.StatusOK {
			t.Errorf("%q fue aceptada", v)
		}
	}
	// Dos cabeceras: solo cuenta la primera.
	r := httptest.NewRequest("GET", "/admin", nil)
	r.Header.Add("Authorization", "Bearer "+tokenAgente)
	r.Header.Add("Authorization", "Bearer "+goodToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	espera(t, rec, http.StatusForbidden)
}

func TestAdversarioFalloDelStoreCierraElPaso(t *testing.T) {
	h := conRoles(Opciones{Agente: func(context.Context, [32]byte) (*Identidad, error) {
		return &Identidad{}, errors.New("base caída")
	}})
	espera(t, desde(h, "1", tokenAgente, "/api/v1/sites"), http.StatusInternalServerError)
}

// Riesgo aceptado en el diseño: el 429 solo sustituye al 401, así que el acierto
// entra igual. La protección es el largo del token; bloquear la IP dejaría fuera a
// quien comparte dirección con un atacante.
func TestAdversarioRiesgoAceptadoTokenValidoNoSeBloquea(t *testing.T) {
	h := conRoles(Opciones{Limite: NuevoLimite(10, time.Minute, time.Now)})
	for i := 0; i < 50; i++ {
		desde(h, "203.0.113.9", "malo", "/api/v1/sites")
	}
	espera(t, desde(h, "203.0.113.9", tokenAgente, "/api/v1/sites"), http.StatusOK)
}

// Un atacante con un /64 de IPv6 (lo normal en cualquier VPS) tiene direcciones
// sin fin, aun pasando por Cloudflare.
func TestAdversarioRotacionIPv6EvadeElLimite(t *testing.T) {
	h := conRoles(Opciones{Limite: NuevoLimite(10, time.Minute, time.Now)})
	for i := 0; i < 200; i++ {
		rec := desde(h, fmt.Sprintf("2001:db8:1:2::%x", i+1), "malo", "/api/v1/sites")
		if rec.Code == http.StatusTooManyRequests {
			return
		}
	}
	t.Error("200 fallos desde el mismo /64 sin un solo 429")
}

// Riesgo aceptado en el diseño: si se llega al origen sin pasar por Cloudflare,
// la cabecera se inventa. Se deja registrado, no falla.
func TestAdversarioRiesgoAceptadoCabeceraInventada(t *testing.T) {
	l := NuevoLimite(10, time.Minute, time.Now)
	h := conRoles(Opciones{Limite: l})
	bloqueos := 0
	for i := 0; i < 100; i++ {
		if desde(h, fmt.Sprintf("10.0.%d.1", i), "malo", "/api/v1/sites").Code == 429 {
			bloqueos++
		}
	}
	t.Logf("100 fallos con CF-Connecting-IP rotativa desde una sola conexión: %d bloqueos", bloqueos)
}

// La clave del mapa es la cabecera tal cual llega (hasta ~1 MB). El tope de
// 10000 entradas no acota los bytes.
func TestAdversarioClaveDeIPSinAcotar(t *testing.T) {
	l := NuevoLimite(10, time.Minute, time.Now)
	h := conRoles(Opciones{Limite: l})
	desde(h, strings.Repeat("a", 512<<10), "malo", "/api/v1/sites")
	for ip := range l.ips {
		if len(ip) > 45 {
			t.Errorf("se guardó una clave de %d bytes como IP", len(ip))
		}
	}
}

func TestAdversarioMapaAcotadoEnNumero(t *testing.T) {
	l := NuevoLimite(10, time.Minute, time.Now)
	for i := 0; i < maxIPs+500; i++ {
		l.fallo(fmt.Sprint(i))
	}
	if len(l.ips) > maxIPs {
		t.Errorf("el mapa creció a %d", len(l.ips))
	}
}

// Con el mapa lleno se expulsa una entrada cualquiera: inundar con IPs puede
// borrar el contador de una IP ya bloqueada. Informativo (el resultado es
// aleatorio por el orden del mapa).
func TestAdversarioInundacionPuedeDesbloquear(t *testing.T) {
	l := NuevoLimite(1, time.Hour, time.Now)
	for i := 0; i < maxIPs; i++ {
		l.fallo(fmt.Sprint(i))
	}
	for i := 0; i < 3000; i++ {
		l.fallo(fmt.Sprintf("nueva-%d", i))
	}
	perdidas := 0
	for i := 0; i < maxIPs; i++ {
		if _, ok := l.ips[fmt.Sprint(i)]; !ok {
			perdidas++
		}
	}
	t.Logf("contadores vigentes expulsados: %d de %d", perdidas, maxIPs)
}

func TestAdversarioLimiteConcurrente(t *testing.T) {
	l := NuevoLimite(10, time.Minute, time.Now)
	var wg sync.WaitGroup
	var mu sync.Mutex
	libres := 0
	for i := 0; i < 500; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, bloqueado := l.fallo("198.51.100.1"); !bloqueado {
				mu.Lock()
				libres++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if libres != 10 {
		t.Errorf("fallos sin bloquear = %d, quiero 10", libres)
	}
}
