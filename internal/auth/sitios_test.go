package auth

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const claveSitio = "una-clave-bien-larga"

func nuevasClaves(t *testing.T) (*ClavesSitios, []byte, *reloj) {
	t.Helper()
	r := &reloj{time.Unix(1000, 0)}
	return NuevasClavesSitios(r.ahora), hashRapido(t, claveSitio), r
}

// hashRapido usa el coste mínimo: con -race, decenas de verificaciones a coste 12
// tardan minutos. El coste real lo comprueba la primera prueba.
func hashRapido(t *testing.T, clave string) []byte {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(clave), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

func TestHashClaveEsLentoConSalYConLargoAcotado(t *testing.T) {
	a, err := HashClave(claveSitio)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := HashClave(claveSitio)
	if string(a) == string(b) || !strings.HasPrefix(string(a), "$2a$12$") || strings.Contains(string(a), claveSitio) {
		t.Fatalf("hash = %s", a)
	}
	for _, mala := range []string{"", "corta", strings.Repeat("a", 73)} {
		if _, err := HashClave(mala); err == nil {
			t.Errorf("%d bytes se aceptó", len(mala))
		}
	}
}

func TestClaveCorrectaEIncorrecta(t *testing.T) {
	c, hash, _ := nuevasClaves(t)
	if ok, espera := c.Verificar("1.1.1.1", "s", hash, claveSitio); !ok || espera != 0 {
		t.Fatal("la clave correcta no entra")
	}
	if ok, espera := c.Verificar("1.1.1.1", "s", hash, "otra-clave-distinta"); ok || espera != 0 {
		t.Fatal("la clave mala entra o bloquea al primer fallo")
	}
}

// Tras diez fallos no se vuelve a verificar: si no, el 429 sería decorativo y se
// podría seguir adivinando.
func TestClaveBloqueaTrasDiezFallos(t *testing.T) {
	c, hash, r := nuevasClaves(t)
	for range 10 {
		c.Verificar("1.1.1.1", "s", hash, "mala-mala-mala")
	}
	if ok, espera := c.Verificar("1.1.1.1", "s", hash, claveSitio); ok || espera <= 0 {
		t.Fatal("bloqueada, la clave correcta no se debe ni comprobar")
	}
	r.t = r.t.Add(61 * time.Second)
	if ok, _ := c.Verificar("1.1.1.1", "s", hash, claveSitio); !ok {
		t.Fatal("pasada la ventana debe entrar")
	}
}

// Quien ya entró desde su IP no se ve afectado por el ataque de otro, pero el
// atacante no puede aprovechar esa caché para probar.
func TestClaveVerificadaQuedaEnCachePorIP(t *testing.T) {
	c, hash, _ := nuevasClaves(t)
	c.Verificar("9.9.9.9", "s", hash, claveSitio)
	for range 10 {
		c.Verificar("1.1.1.1", "s", hash, "mala-mala-mala")
		c.Verificar("9.9.9.9", "s", hash, "mala-mala-mala")
	}
	if ok, _ := c.Verificar("9.9.9.9", "s", hash, claveSitio); !ok {
		t.Fatal("el visitante ya verificado perdió el acceso")
	}
	if ok, _ := c.Verificar("1.1.1.1", "s", hash, claveSitio); ok {
		t.Fatal("un atacante bloqueado entró por la caché de otro")
	}
	otro := hashRapido(t, "la-clave-nueva-del-sitio")
	if ok, _ := c.Verificar("9.9.9.9", "s", otro, claveSitio); ok {
		t.Fatal("tras cambiar la clave, la anterior sigue sirviendo")
	}
}

func TestClaveLimiteGlobalPorSitio(t *testing.T) {
	c, hash, _ := nuevasClaves(t)
	for i := range 60 {
		c.Verificar(fmt.Sprintf("10.0.0.%d", i), "s", hash, "mala-mala-mala")
	}
	if ok, espera := c.Verificar("10.0.1.1", "s", hash, claveSitio); ok || espera <= 0 {
		t.Fatal("con IP rotadas el sitio debe quedar frenado")
	}
}

func TestClaveLimiteConConcurrencia(t *testing.T) {
	c, hash, _ := nuevasClaves(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	probadas := 0
	for range 25 {
		wg.Go(func() {
			if _, espera := c.Verificar("1.1.1.1", "s", hash, "mala-mala-mala"); espera == 0 {
				mu.Lock()
				probadas++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if probadas != 10 {
		t.Fatalf("se verificaron %d claves en paralelo, quiero 10", probadas)
	}
}
