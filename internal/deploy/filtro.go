package deploy

import (
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// patronesExcluidos son los que no se publican salvo que la configuración los
// quite: claves privadas, dependencias e instrucciones para agentes. Se comparan
// con cada segmento de la ruta, sin distinguir mayúsculas.
var patronesExcluidos = []string{
	"*.pem", "*.key", "*.p12", "*.pfx", "*.ppk",
	"id_rsa", "id_dsa", "id_ecdsa", "id_ed25519",
	"node_modules", "claude.md", "agents.md",
}

// soloEnLaRaiz son los patrones que solo cuentan en la raíz publicada: más abajo,
// node_modules/ puede ser parte de una exportación web (Expo deja ahí fuentes).
var soloEnLaRaiz = map[string]bool{"node_modules": true}

// ListaExclusion combina los patrones predeterminados con extra, separados por
// coma: cada uno se suma, y "!patrón" quita un predeterminado.
func ListaExclusion(extra string) ([]string, error) {
	lista := slices.Clone(patronesExcluidos)
	for _, p := range strings.Split(extra, ",") {
		p = strings.ToLower(strings.TrimSpace(p))
		if p == "" {
			continue
		}
		p, quitar := strings.CutPrefix(p, "!")
		if _, err := path.Match(p, "x"); err != nil || p == "" || strings.Contains(p, "/") {
			return nil, fmt.Errorf("patrón de exclusión no válido %q: se compara con un nombre, sin \"/\"", p)
		}
		if quitar {
			antes := len(lista)
			lista = slices.DeleteFunc(lista, func(v string) bool { return v == p })
			if len(lista) == antes {
				return nil, fmt.Errorf("\"!%s\" no quita nada: ese patrón no está en la lista", p)
			}
			continue
		}
		if ok, _ := path.Match(p, "index.html"); ok {
			return nil, fmt.Errorf("el patrón %q excluye index.html: no se podría publicar nada", p)
		}
		lista = append(lista, p)
	}
	return lista, nil
}

// excluido dice si la ruta, relativa a la raíz publicada y con "/", no se
// publica. Solo mira el último segmento: el recorrido no entra en lo excluido.
func (d *AgentSites) excluido(rel string) bool {
	rel = strings.ToLower(rel)
	nombre := path.Base(rel)
	for _, p := range d.Excluir {
		if soloEnLaRaiz[p] && rel != nombre {
			continue
		}
		if ok, _ := path.Match(p, nombre); ok {
			return true
		}
	}
	return false
}

// Topes de la búsqueda de secretos: es un aviso, no puede frenar un deploy.
const (
	maxBytesPorArchivo = 2 << 20
	maxBytesRevisados  = 64 << 20
	maxAvisos          = 20
)

var secretos = []struct {
	tipo string
	re   *regexp.Regexp
}{
	{"clave privada", regexp.MustCompile(`-----BEGIN [A-Z ]{0,30}PRIVATE KEY(?: BLOCK)?-----`)},
	{"clave de AWS", regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{"token de GitHub", regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{50,})`)},
	{"token de GitLab", regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}`)},
	{"token de Slack", regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{20,}`)},
	{"clave de Stripe", regexp.MustCompile(`\b[sr]k_live_[A-Za-z0-9]{20,}`)},
	{"clave de API de IA", regexp.MustCompile(`\bsk-(?:ant|proj|svcacct)-[A-Za-z0-9_-]{30,}`)},
	{"clave de Google", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}`)},
	{"token de AgentSites", regexp.MustCompile(`\b(?:agt_|whsec_)[A-Za-z0-9_-]{43}`)},
}

// revision acumula los avisos de secretos de una publicación.
type revision struct {
	leidos int64
	avisos []string
}

// revisar busca secretos en un archivo ya copiado. El aviso lleva la ruta y el
// tipo, nunca lo encontrado. Un archivo ilegible no detiene la publicación.
func (r *revision) revisar(ruta, rel string) {
	if len(r.avisos) >= maxAvisos || r.leidos >= maxBytesRevisados {
		return
	}
	f, err := os.Open(ruta)
	if err != nil {
		return
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxBytesPorArchivo))
	if err != nil {
		return
	}
	r.leidos += int64(len(b))
	for _, s := range secretos {
		if s.re.Match(b) {
			r.avisos = append(r.avisos, fmt.Sprintf("posible %s en %s", s.tipo, legible(rel)))
			return
		}
	}
}

// legible prepara para el log una ruta elegida por quien publica: tacha lo que
// parezca un secreto y escapa los saltos de línea y demás controles.
func legible(rel string) string {
	for _, s := range secretos {
		rel = s.re.ReplaceAllString(rel, "[oculto]")
	}
	if strings.ContainsFunc(rel, func(r rune) bool { return !unicode.IsPrint(r) }) || len(rel) > 200 {
		rel = strconv.Quote(rel)
		if len(rel) > 200 {
			rel = rel[:200] + "…"
		}
	}
	return rel
}
