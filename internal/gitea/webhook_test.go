package gitea

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

// -- verificación de firma --

func firmar(t *testing.T, secret string, body []byte) string {
	t.Helper()
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

func TestVerificarFirmaAceptaFirmaCorrecta(t *testing.T) {
	secret := "whsec_abc123"
	body := []byte(`{"ref":"refs/heads/main"}`)
	if err := VerifyWebhookSignature(secret, firmar(t, secret, body), body); err != nil {
		t.Fatalf("una firma correcta debe aceptarse: %v", err)
	}
}

func TestVerificarFirmaRechazaFirmaIncorrecta(t *testing.T) {
	body := []byte(`{"ref":"refs/heads/main"}`)
	casos := []struct {
		nombre    string
		secret    string
		firma     string
		wantError bool
	}{
		{"firma inventada", "whsec_abc123", "00" + strings.Repeat("0", 62), true},
		{"firma vacía", "whsec_abc123", "", true},
		{"firma de otro cuerpo", "whsec_abc123", firmar(t, "whsec_abc123", []byte("otro cuerpo")), true},
		{"hex con prefijo sha256=", "whsec_abc123", "sha256=" + firmar(t, "whsec_abc123", body), true},
		{"no es hex", "whsec_abc123", "no-es-hex", true},
	}
	for _, c := range casos {
		err := VerifyWebhookSignature(c.secret, c.firma, body)
		if c.wantError && err == nil {
			t.Errorf("%s: debe rechazarse", c.nombre)
		}
		if !c.wantError && err != nil {
			t.Errorf("%s: debe aceptarse, err=%v", c.nombre, err)
		}
	}
	// Hex en MAYÚSCULAS: válido y debe aceptarse. Gitea manda minúsculas, pero
	// hex.EncodeToString y hex.DecodeString acordan mayúsculas/minúsculas, y
	// rechazar el case correcto sería una incompatibilidad con un cliente legítimo.
	if err := VerifyWebhookSignature("whsec_abc123", strings.ToUpper(firmar(t, "whsec_abc123", body)), body); err != nil {
		t.Errorf("una firma en hex mayúsculas es válida y debe aceptarse: %v", err)
	}
	// Y con otro secreto (pero firma bien formada) sí se rechaza.
	if err := VerifyWebhookSignature("whsec_abc123", firmar(t, "whsec-otro-secreto", body), body); err == nil {
		t.Error("una firma hecha con otro secreto debe rechazarse")
	}
}

// El secreto vacío: si el sitio no tiene secreto configurado, la comparación
// sería HMAC con clave vacía, que cualquiera puede calcular. Por eso es un error
// explícito y no un "pasa todo".
func TestVerificarFirmaRechazaSecretoVacio(t *testing.T) {
	body := []byte(`{"x":1}`)
	firma := firmar(t, "", body)
	if err := VerifyWebhookSignature("", firma, body); err == nil {
		t.Error("con secreto vacío debe rechazarse: cualquiera puede calcular un HMAC con clave vacía")
	}
}

func TestVerificarFirmaNoFallaConCuerposGrandes(t *testing.T) {
	secret := "whsec_abc123"
	body := []byte(strings.Repeat("A", 3*1024*1024)) // 3 MB
	if err := VerifyWebhookSignature(secret, firmar(t, secret, body), body); err != nil {
		t.Errorf("un cuerpo de 3 MB con firma correcta debe aceptarse: %v", err)
	}
}

// -- parseo del payload --

func TestParsearPush(t *testing.T) {
	body := []byte(`{
	  "ref": "refs/heads/main",
	  "after": "64fe569f6bba8ddd31c47faa1fd9a3c75ca899c9",
	  "before": "0000000000000000000000000000000000000000",
	  "repository": {
	    "full_name": "acme/agentsites-test",
	    "clone_url": "https://gitea.example.com/acme/agentsites-test.git",
	    "html_url": "https://gitea.example.com/acme/agentsites-test",
	    "owner": {"username": "acme"}
	  },
	  "sender": {"username": "alguien"},
	  "commits": [{"id":"64fe569","message":"cambio","url":"https://x/1","added":["a.html"],"removed":[],"modified":["b.html"]}],
	  "head_commit": {"id":"64fe569","message":"cambio","url":"https://x/1"}
	}`)

	p, err := ParsePush(body)
	if err != nil {
		t.Fatalf("parsearPush: %v", err)
	}
	if p.Ref != "refs/heads/main" {
		t.Errorf("ref = %q", p.Ref)
	}
	if p.Rama() != "main" {
		t.Errorf("Rama() = %q, quiero main", p.Rama())
	}
	if p.After == "" || len(p.After) != 40 {
		t.Errorf("after = %q, quiero un sha1 de 40", p.After)
	}
	if p.Repo.FullName != "acme/agentsites-test" {
		t.Errorf("full_name = %q", p.Repo.FullName)
	}
	if p.HeadCommit == nil || p.HeadCommit.ID != "64fe569" {
		t.Errorf("head_commit mal parseado: %+v", p.HeadCommit)
	}
}

// El nombre de la rama sale de "refs/heads/main". Si el push es de un tag, la
// rama NO es "main": desplegar en un push de tag publicaría la última versión de
// main sin querer.
func TestRamaDeTagNoEsMain(t *testing.T) {
	casos := []struct {
		ref    string
		quiere string
		esTag  bool
	}{
		{"refs/heads/main", "main", false},
		{"refs/heads/feature/nueva", "feature/nueva", false},
		{"refs/tags/v1.0.0", "v1.0.0", true},
		{"", "", false},
	}
	for _, c := range casos {
		p := &PayloadPush{Ref: c.ref}
		if got := p.Rama(); got != c.quiere {
			t.Errorf("ref %q: Rama() = %q, quiero %q", c.ref, got, c.quiere)
		}
		if got := p.EsTag(); got != c.esTag {
			t.Errorf("ref %q: EsTag() = %v, quiero %v", c.ref, got, c.esTag)
		}
	}
}

func TestParsearPushRechazaJSONInvalido(t *testing.T) {
	for _, body := range []string{``, `{`, `no es json`, `[]`, `null`} {
		if _, err := ParsePush([]byte(body)); err == nil {
			t.Errorf("cuerpo %q debe rechazarse", body)
		}
	}
}

// Un cuerpo JSON válido pero sin los campos del push: se parsea, y quien decide
// si sirve es el handler (que compara la rama y el repo). El parseo no debe fallar
// aquí o un evento raro (un hook mal configurado) devolvería 500.
func TestParsearPushAceptaJSONMinimo(t *testing.T) {
	p, err := ParsePush([]byte(`{}`))
	if err != nil {
		t.Fatalf("un {} debe parsearse (el handler decide si aplica): %v", err)
	}
	if p.Ref != "" || p.After != "" {
		t.Errorf("un {} no debe inventar datos: %+v", p)
	}
}

// -- decisión: ¿aplica este push? --

func TestDebeDesplegar(t *testing.T) {
	casos := []struct {
		nombre  string
		payload PayloadPush
		repo    string
		branch  string
		quiere  bool
		razon   string
	}{
		{
			nombre: "push a la rama correcta",
			payload: PayloadPush{Ref: "refs/heads/main", After: "abc1234567890123456789012345678901234567",
				Repo: struct {
					FullName string `json:"full_name"`
					CloneURL string `json:"clone_url"`
					HTMLURL  string `json:"html_url"`
					Owner    struct {
						Username string `json:"username"`
					} `json:"owner"`
				}{FullName: "owner/repo"}},
			repo: "owner/repo", branch: "main", quiere: true,
		},
		{
			nombre:  "push a otra rama",
			payload: PayloadPush{Ref: "refs/heads/develop", After: "abc"},
			repo:    "owner/repo", branch: "main", quiere: false,
			razon: "el sitio está en main; un push a develop no debe publicar nada",
		},
		{
			nombre: "push de otro repo",
			payload: PayloadPush{Ref: "refs/heads/main", After: "abc", Repo: struct {
				FullName string `json:"full_name"`
				CloneURL string `json:"clone_url"`
				HTMLURL  string `json:"html_url"`
				Owner    struct {
					Username string `json:"username"`
				} `json:"owner"`
			}{FullName: "otro/repo"}},
			repo: "owner/repo", branch: "main", quiere: false,
			razon: "un sitio no debe desplegarse por el push de otro repo",
		},
		{
			nombre:  "borrado de rama (after todo ceros)",
			payload: PayloadPush{Ref: "refs/heads/main", After: "0000000000000000000000000000000000000000"},
			repo:    "owner/repo", branch: "main", quiere: false,
			razon: "when after is all zeros the branch was deleted; there is nothing to publish",
		},
		{
			nombre:  "push de un tag",
			payload: PayloadPush{Ref: "refs/tags/v1.0", After: "abc1234567890123456789012345678901234567"},
			repo:    "owner/repo", branch: "main", quiere: false,
			razon: "un tag no debe disparar un despliegue: publicaría main sin avisar",
		},
		{
			nombre:  "payload vacio",
			payload: PayloadPush{},
			repo:    "owner/repo", branch: "main", quiere: false,
		},
	}
	for _, c := range casos {
		got, razon := ShouldDeploy(c.payload, c.repo, c.branch)
		if got != c.quiere {
			t.Errorf("%s: debeDesplegar = %v, quiero %v (%s)", c.nombre, got, c.quiere, c.razon)
		}
		if !got && razon == "" && c.razon != "" {
			t.Errorf("%s: cuando no despliega debe decir por qué", c.nombre)
		}
	}
}

// El repo se compara con owner/repo, pero el payload puede traer el repo de dos
// formas distintas según la versión de Gitea. El matching tiene que tolerar el
// case sin dejar de ser exacto.
func TestComparacionDeRepoToleraCase(t *testing.T) {
	repo := struct {
		FullName string `json:"full_name"`
		CloneURL string `json:"clone_url"`
		HTMLURL  string `json:"html_url"`
		Owner    struct {
			Username string `json:"username"`
		} `json:"owner"`
	}{FullName: "Owner/Repo"}

	for _, entrada := range []string{"Owner/Repo", "owner/repo"} {
		p := PayloadPush{
			Ref: "refs/heads/main", After: "abc1234567890123456789012345678901234567", Repo: repo,
		}
		if ok, _ := ShouldDeploy(p, entrada, "main"); !ok {
			t.Errorf("el repo %q debería casar con Owner/Repo (Gitea no garantiza el case)", entrada)
		}
	}
	// Pero sigue sin casar con otro repo.
	p := PayloadPush{Ref: "refs/heads/main", After: "abc1234567890123456789012345678901234567", Repo: repo}
	if ok, _ := ShouldDeploy(p, "otro/repo", "main"); ok {
		t.Error("no debe casar con otro repo")
	}
}
