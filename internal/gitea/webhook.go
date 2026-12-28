package gitea

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Errores del webhook.
var (
	ErrFirmaInvalida = errors.New("firma del webhook inválida")
	ErrPayloadVacio  = errors.New("payload del webhook vacío")
)

// verificarFirma comprueba la firma HMAC-SHA256 del cuerpo.
//
// Gitea 1.25+ ya NO manda el secreto en el cuerpo del webhook (eso era un
// cambio deliberado: el secreto en el payload acababa en los logs de cualquier
// proxy). Lo que manda es la cabecera X-Gitea-Signature: el HMAC-SHA256 del cuerpo
// CRUDO, en hex, sin prefijo. Por eso la firma se calcula sobre los bytes
// exactos que se leyeron, no sobre un JSON re-marshaleado: re-marshalear cambia
// el orden de las claves y la firma no casaría.
//
// La comparación es con hmac.Equal (tiempo constante). Con == , el tiempo
// dependería de cuántos bytes coinciden y se podría adivinar la firma.
//
// Lo que la firma NO prueba: que el mensaje sea reciente. Quien capturó un
// payload firmado puede reenviarlo indefinidamente y la firma seguirá siendo
// válida. Contra eso está el que el handler ignore pushes cuyo 'after' no cambió
// (mismo SHA = nada nuevo que publicar), no la firma.
func VerifyWebhookSignature(secret, firma string, body []byte) error {
	if secret == "" {
		return fmt.Errorf("%w: el sitio no tiene secreto configurado", ErrFirmaInvalida)
	}
	if firma == "" {
		return fmt.Errorf("%w: falta la cabecera X-Gitea-Signature", ErrFirmaInvalida)
	}
	esperada, err := hex.DecodeString(firma)
	if err != nil {
		// No es hex: o no es una firma nuestra, o alguien quiere que se acepte
		// algo que no Understand. Se rechaza sin más.
		return fmt.Errorf("%w: la firma no es hexadecimal válido", ErrFirmaInvalida)
	}
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	if !hmac.Equal(esperada, m.Sum(nil)) {
		return ErrFirmaInvalida
	}
	return nil
}

// payloadPush es el PushPayload de Gitea, reducido a lo que el deploy necesita.
// No se documenta en el swagger de la instancia (verificado: no existe la
// definición PushPayload), así que los campos se han derivado del payload real
// y del código fuente de Gitea. Solo se leen campos que existen en 1.2x.
type PayloadPush struct {
	Ref    string `json:"ref"`
	After  string `json:"after"`
	Before string `json:"before"`

	Repo struct {
		FullName string `json:"full_name"`
		CloneURL string `json:"clone_url"`
		HTMLURL  string `json:"html_url"`
		Owner    struct {
			Username string `json:"username"`
		} `json:"owner"`
	} `json:"repository"`

	Sender struct {
		Username string `json:"username"`
	} `json:"sender"`

	Commits []struct {
		ID       string   `json:"id"`
		Message  string   `json:"message"`
		URL      string   `json:"url"`
		Added    []string `json:"added"`
		Removed  []string `json:"removed"`
		Modified []string `json:"modified"`
	} `json:"commits"`

	HeadCommit *struct {
		ID      string `json:"id"`
		Message string `json:"message"`
		URL     string `json:"url"`
	} `json:"head_commit"`
}

// Rama extrae la rama de "refs/heads/main". Si la ref es de un tag, devuelve el
// nombre del tag; el handler usa EsTag para no desplegar.
func (p *PayloadPush) Rama() string {
	s := p.Ref
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "refs/heads/") {
		return strings.TrimPrefix(s, "refs/heads/")
	}
	if strings.HasPrefix(s, "refs/tags/") {
		return strings.TrimPrefix(s, "refs/tags/")
	}
	// Una ref con otra forma: se devuelve entera y EsTag decidirá.
	return s
}

// EsTag dice si la ref es de un tag. Un push de tag no dispara un deploy: si lo
// hiciera, publicar "v1.0.0" para un sitio en main sería publicar la última
// versión de main sin que nadie lo pidiera.
func (p *PayloadPush) EsTag() bool {
	return strings.HasPrefix(p.Ref, "refs/tags/")
}

// esBorradoDeRama dice si el push es el borrado de una rama. Cuando una rama se
// borra, Gitea manda 'after' con 40 ceros. No hay nada que publicar.
func (p *PayloadPush) esBorradoDeRama() bool {
	return p.After != "" && strings.Trim(p.After, "0") == ""
}

// parsearPush deserializa el cuerpo. Devuelve error solo si no es JSON válido; un
// JSON válido pero sin campos de push se acepta (el handler decide si aplica).
func ParsePush(body []byte) (*PayloadPush, error) {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return nil, ErrPayloadVacio
	}
	// json.Unmarshal acepta "null" sin error y deja la variable intacta, así que
	// un cuerpo "null" llegaría hasta el handler como un push vacío. Se rechaza
	// aquí: un webhook de Gitea manda siempre un objeto.
	if trimmed == "null" {
		return nil, fmt.Errorf("%w: el cuerpo es 'null'", ErrPayloadVacio)
	}
	var p PayloadPush
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, fmt.Errorf("payload del webhook no es JSON válido: %w", err)
	}
	return &p, nil
}

// debeDesplegar decide si un push concreto debe disparar un deploy del sitio
// dado, y explica por qué cuando no.
//
// Reglas, en orden de importance para la seguridad:
//  1. el repo del push tiene que ser el del sitio (un sitio no se despliega por el
//     push de otro repo, ni aunque el secreto sea el mismo);
//  2. no es un tag;
//  3. no es el borrado de una rama;
//  4. la rama es la del sitio.
func ShouldDeploy(p PayloadPush, repoSlug, branch string) (bool, string) {
	if p.Ref == "" {
		return false, "payload sin ref"
	}
	if p.EsTag() {
		return false, "es un push de tag, no de rama"
	}
	if p.esBorradoDeRama() {
		return false, "la rama se ha borrado"
	}
	if p.Repo.FullName != "" {
		if !strings.EqualFold(p.Repo.FullName, repoSlug) {
			return false, fmt.Sprintf("el push es de %q y el sitio es %q", p.Repo.FullName, repoSlug)
		}
	} else if p.Repo.CloneURL != "" {
		// Sin full_name: se intenta con la clone_url, que lleva owner/repo al final.
		if !urlEsRepo(p.Repo.CloneURL, repoSlug) {
			return false, fmt.Sprintf("el push es de %q y el sitio es %q", p.Repo.CloneURL, repoSlug)
		}
	} else {
		return false, "el payload no dice de qué repo es el push"
	}
	if branch != "" && p.Rama() != branch {
		return false, fmt.Sprintf("el push es a la rama %q y el sitio sigue %q", p.Rama(), branch)
	}
	return true, ""
}

// RepoSlug extrae "owner/repo" de una URL de clonación. Es lo que permite
// comparar el repo de un push con el del sitio sin depender del host (un mirror
// o un alias pueden tener otro host) y sin credenciales.
//
//	https://gitea.example.com/owner/repo.git  ->  owner/repo
//	https://user:pass@host/owner/repo.git      ->  owner/repo
//	https://host/owner/sub/repo.git            ->  owner/sub/repo
//	""  ->  ""
func RepoSlug(cloneURL string) string {
	s := cloneURL
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	} else if i := strings.Index(s, "@"); i >= 0 && !strings.Contains(s[:i], "/") {
		// SCP-like: git@host:owner/repo.git
		s = s[i+1:]
		s = strings.Replace(s, ":", "/", 1)
	}
	// quitar el host: hasta la primera barra
	if i := strings.Index(s, "/"); i >= 0 {
		s = s[i+1:]
	} else {
		return ""
	}
	// quitar credenciales embebidas
	if i := strings.Index(s, "@"); i >= 0 {
		if j := strings.Index(s, "/"); j < 0 || j > i {
			s = s[i+1:]
		}
	}
	s = strings.TrimSuffix(s, ".git")
	s = strings.TrimSuffix(s, "/")
	if s == "" {
		return ""
	}
	return s
}

// urlEsRepo dice si una clone_url corresponde a un owner/repo. Solo compara el
// final de la ruta: el host puede ser distinto (un mirror, un alias) y lo que
// importa es que sea el mismo repositorio.
func urlEsRepo(cloneURL, repoSlug string) bool {
	s := cloneURL
	s = strings.TrimSuffix(s, ".git")
	// quitar esquema y host
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.Index(s, "/"); i >= 0 {
		s = s[i+1:]
	} else {
		return false
	}
	// quitar credenciales si las hubiera
	if i := strings.Index(s, "@"); i >= 0 {
		if j := strings.Index(s, "/"); j < 0 || j > i {
			s = s[i+1:]
		}
	}
	return strings.EqualFold(s, repoSlug)
}
