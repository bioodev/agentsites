package auth

import (
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"
)

// maxIPs acota la memoria: la IP sale de una cabecera que se puede inventar.
const maxIPs = 10000

// Limite cuenta los intentos fallidos por IP en una ventana de tiempo.
type Limite struct {
	mu      sync.Mutex
	max     int
	ventana time.Duration
	ahora   func() time.Time
	ips     map[string]intentos
}

type intentos struct {
	n     int
	desde time.Time
}

// NuevoLimite permite max fallos por ventana; el siguiente se rechaza.
func NuevoLimite(max int, ventana time.Duration, ahora func() time.Time) *Limite {
	return &Limite{max: max, ventana: ventana, ahora: ahora, ips: map[string]intentos{}}
}

// fallo anota un intento fallido y dice cuánto esperar si ya se pasó del máximo.
func (l *Limite) fallo(ip string) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	t := l.ahora()
	v, existe := l.ips[ip]
	if !existe && len(l.ips) >= maxIPs {
		l.liberar(t)
	}
	if !existe || t.Sub(v.desde) >= l.ventana {
		v = intentos{desde: t}
	}
	v.n++
	l.ips[ip] = v
	return v.desde.Add(l.ventana).Sub(t), v.n > l.max
}

// agotado devuelve cuánto queda de ventana si ya se llegó al máximo de fallos,
// o cero. No cuenta un intento.
func (l *Limite) agotado(ip string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	v, existe := l.ips[ip]
	queda := v.desde.Add(l.ventana).Sub(l.ahora())
	if !existe || v.n < l.max || queda <= 0 {
		return 0
	}
	return queda
}

// liberar quita las entradas vencidas y, si no basta, una cualquiera.
func (l *Limite) liberar(t time.Time) {
	for ip, v := range l.ips {
		if t.Sub(v.desde) >= l.ventana {
			delete(l.ips, ip)
		}
	}
	for ip := range l.ips {
		if len(l.ips) < maxIPs {
			return
		}
		delete(l.ips, ip)
	}
}

// IPDe devuelve la IP del visitante con la que se cuentan los límites.
func IPDe(r *http.Request) string { return ipDe(r) }

// ipDe usa la IP que informa Cloudflare y, si falta o no es una dirección, la de
// la conexión. Devuelve la forma canónica y sin zona, así la clave es corta.
func ipDe(r *http.Request) string {
	if ip, err := netip.ParseAddr(r.Header.Get("CF-Connecting-IP")); err == nil {
		ip = ip.WithZone("")
		// Un solo equipo suele tener un /64 entero: se cuenta junto.
		if ip.Is6() && !ip.Is4In6() {
			red, _ := ip.Prefix(64)
			return red.Addr().String()
		}
		return ip.String()
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
