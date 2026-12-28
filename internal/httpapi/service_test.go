package httpapi

import "testing"

// El log de un deploy escribe el source_url. Si esa URL trajera credenciales
// (porque alguien la guardó así por la API), quedarían escritas en un sitio
// accesible. Lo que va al log es solo owner/repo.
func TestSoloOwnerRepoStripsCredentials(t *testing.T) {
	casos := []struct {
		in     string
		quiere string
	}{
		{"https://gitea.example.com/OWNER/REPO.git", "OWNER/REPO"},
		{"https://gitea.example.com/o/r", "o/r"},
		{"https://user:pass@host/o/r.git", "o/r"},
		{"https://user@host/o/r.git", "o/r"},
		{"http://127.0.0.1:3000/o/r.git", "o/r"},
		{"gitea.example.com/o/r.git", "o/r"},
		{"", "(desconocida)"},
		{"https://host", "(desconocida)"},
		{"https://gitea.example.com/a/b/c.git", "a/b/c"},
	}
	for _, c := range casos {
		got := soloOwnerRepo(c.in)
		if got != c.quiere {
			t.Errorf("soloOwnerRepo(%q) = %q, quiero %q", c.in, got, c.quiere)
		}
		// Lo importante: nunca debe devolver algo con credenciales.
		if containsCredenciales(got) {
			t.Errorf("soloOwnerRepo(%q) = %q: quedan credenciales", c.in, got)
		}
	}
}

func containsCredenciales(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '@' {
			return true
		}
	}
	return false
}
