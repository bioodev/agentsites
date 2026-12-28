package gitea

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// TestTokenSoloViajaAGitea comprueba que la credencial no se entrega a un
// servidor distinto del Gitea configurado, aunque este la pida.
func TestTokenSoloViajaAGitea(t *testing.T) {
	var recibio atomic.Bool
	forja := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			recibio.Store(true)
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="x"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer forja.Close()

	casos := []struct {
		nombre string
		webURL string
		quiere bool
	}{
		{"otro servidor", "https://gitea.ejemplo.test", false},
		{"el Gitea configurado", forja.URL, true},
	}
	for _, caso := range casos {
		t.Run(caso.nombre, func(t *testing.T) {
			recibio.Store(false)
			c, err := New(ClientOptions{Token: "token-falso", WebURL: caso.webURL})
			if err != nil {
				t.Fatal(err)
			}
			// El clon falla siempre: la forja responde 401.
			_, _ = c.Clone(t.Context(), CloneOptions{URL: forja.URL + "/a/b.git", DestDir: filepath.Join(t.TempDir(), "r")})
			if recibio.Load() != caso.quiere {
				t.Errorf("credencial enviada = %v, quiero %v", recibio.Load(), caso.quiere)
			}
		})
	}
}
