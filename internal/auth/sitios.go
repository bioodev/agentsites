package auth

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	// MinClaveSitio y MaxClaveSitio son bytes; bcrypt no mira más allá de 72.
	MinClaveSitio = 12
	MaxClaveSitio = 72

	costeClave = 12

	// Fallos por minuto antes de dejar de verificar. El tope por sitio frena a
	// quien rota de IP (o inventa CF-Connecting-IP llegando directo al origen), a
	// cambio de dejar fuera un minuto a los visitantes nuevos durante un ataque.
	maxFallosPorIP    = 10
	maxFallosPorSitio = 60

	vigenciaClave = time.Hour
	maxEnCache    = 10000
)

// ErrClaveInvalida indica que la clave elegida no cumple el largo.
var ErrClaveInvalida = errors.New("clave no válida")

// HashClave calcula el hash bcrypt, lento y con sal, de la clave de un sitio.
func HashClave(clave string) ([]byte, error) {
	if len(clave) < MinClaveSitio || len(clave) > MaxClaveSitio {
		return nil, fmt.Errorf("%w: debe tener entre %d y %d bytes", ErrClaveInvalida, MinClaveSitio, MaxClaveSitio)
	}
	return bcrypt.GenerateFromPassword([]byte(clave), costeClave)
}

// ClavesSitios verifica las claves de los sitios privados con límite de intentos.
//
// Con autenticación Basic el navegador manda la clave en cada archivo, así que
// los aciertos se recuerdan en memoria un rato. La clave de esa caché incluye el
// hash (cambiar la contraseña la invalida) y la IP (así un atacante bloqueado no
// puede usar la caché de otro visitante para seguir probando).
type ClavesSitios struct {
	ahora    func() time.Time
	porIP    *Limite
	porSitio *Limite

	// verificando deja correr un bcrypt a la vez: acota la CPU y hace que
	// comprobar el límite y contar el fallo sean un solo paso.
	verificando sync.Mutex

	mu    sync.Mutex
	cache map[[32]byte]time.Time
}

// NuevasClavesSitios crea el verificador; ahora permite fijar el reloj.
func NuevasClavesSitios(ahora func() time.Time) *ClavesSitios {
	return &ClavesSitios{
		ahora:    ahora,
		porIP:    NuevoLimite(maxFallosPorIP, time.Minute, ahora),
		porSitio: NuevoLimite(maxFallosPorSitio, time.Minute, ahora),
		cache:    map[[32]byte]time.Time{},
	}
}

// Verificar dice si la clave corresponde al hash del sitio. Si espera es mayor
// que cero, hay demasiados fallos y la clave no se ha comprobado.
func (c *ClavesSitios) Verificar(ip, slug string, hash []byte, clave string) (ok bool, espera time.Duration) {
	if len(clave) > MaxClaveSitio {
		clave = "" // bcrypt la truncaría
	}
	// El hash de bcrypt tiene largo fijo y no lleva bytes nulos, ni la IP.
	k := sha256.Sum256([]byte(string(hash) + "\x00" + ip + "\x00" + clave))
	if c.recordada(k) {
		return true, 0
	}
	if espera := c.bloqueo(ip, slug); espera > 0 {
		return false, espera
	}

	c.verificando.Lock()
	defer c.verificando.Unlock()
	// Mientras esperaba, otra petición pudo verificar lo mismo o agotar el cupo.
	if c.recordada(k) {
		return true, 0
	}
	if espera := c.bloqueo(ip, slug); espera > 0 {
		return false, espera
	}
	if clave == "" || bcrypt.CompareHashAndPassword(hash, []byte(clave)) != nil {
		c.porIP.fallo(ip)
		c.porSitio.fallo(slug)
		return false, 0
	}
	c.recordar(k)
	return true, 0
}

func (c *ClavesSitios) bloqueo(ip, slug string) time.Duration {
	return max(c.porIP.agotado(ip), c.porSitio.agotado(slug))
}

func (c *ClavesSitios) recordada(k [32]byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ahora().Before(c.cache[k])
}

func (c *ClavesSitios) recordar(k [32]byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Solo entran aciertos, así que llenarla exige conocer la clave.
	if len(c.cache) >= maxEnCache {
		clear(c.cache)
	}
	c.cache[k] = c.ahora().Add(vigenciaClave)
}
