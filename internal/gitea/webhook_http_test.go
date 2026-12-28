package gitea

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// -- la parte HTTP del webhook --

// El TestHelper simula lo que Gitea manda: POST con X-Gitea-Event, X-Gitea-Delivery,
// X-Gitea-Signature y el cuerpo. Devuelve el recorder para que el handler se pueda
// probar entero.

func postWebhook(t *testing.T, h http.Handler, secret, evento, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest("POST", "/hook", nil)
	} else {
		req = httptest.NewRequest("POST", "/hook", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	if evento != "" {
		req.Header.Set("X-Gitea-Event", evento)
		req.Header.Set("X-Gitea-Delivery", "12345678-1234-1234-1234-123456789abc")
	}
	if secret != "" && body != "" {
		m := hmac.New(sha256.New, []byte(secret))
		m.Write([]byte(body))
		req.Header.Set("X-Gitea-Signature", hex.EncodeToString(m.Sum(nil)))
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// Un handler de ejemplo que aplica las reglas, para probar el flujo HTTP completo.
func handlerDePrueba(secret string, deploys *int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := readAll(r)
		if err := VerifyWebhookSignature(secret, r.Header.Get("X-Gitea-Signature"), body); err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte("firma invalida"))
			return
		}
		ev := r.Header.Get("X-Gitea-Event")
		if ev != "push" {
			// Los demás eventos se ignoran con 200: Gitea los manda si el hook está
			// en "all events", y devolver 4xx los marcaría como fallidos.
			w.WriteHeader(http.StatusOK)
			w.Write([]byte("ignorado"))
			return
		}
		p, err := ParsePush(body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if ok, _ := ShouldDeploy(*p, "owner/repo", "main"); !ok {
			w.WriteHeader(http.StatusOK)
			w.Write([]byte("no aplica"))
			return
		}
		*deploys++
		w.WriteHeader(http.StatusAccepted)
	})
}

func readAll(r *http.Request) []byte {
	if r.Body == nil {
		return nil
	}
	b := new(strings.Builder)
	buf := make([]byte, 4096)
	for {
		n, err := r.Body.Read(buf)
		if n > 0 {
			b.Write(buf[:n])
		}
		if err != nil {
			break
		}
	}
	return []byte(b.String())
}

const pushBody = `{
  "ref": "refs/heads/main",
  "after": "64fe569f6bba8ddd31c47faa1fd9a3c75ca899c9",
  "repository": {"full_name": "owner/repo", "clone_url": "https://gitea.example.com/owner/repo.git"},
  "sender": {"username": "alguien"},
  "head_commit": {"id": "64fe569", "message": "cambio"}
}`

func TestWebhookFirmaCorrectaDespliega(t *testing.T) {
	deploys := 0
	h := handlerDePrueba("secreto", &deploys)
	rec := postWebhook(t, h, "secreto", "push", pushBody)
	if rec.Code != http.StatusAccepted {
		t.Errorf("status = %d, quiero 202: %s", rec.Code, rec.Body.String())
	}
	if deploys != 1 {
		t.Errorf("deploys = %d, quiero 1", deploys)
	}
}

func TestWebhookFirmaIncorrectaRechazada(t *testing.T) {
	deploys := 0
	h := handlerDePrueba("secreto-real", &deploys)
	rec := postWebhook(t, h, "secreto-falso", "push", pushBody)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, quiero 401", rec.Code)
	}
	if deploys != 0 {
		t.Errorf("una firma inválida NO debe desplegar, pero se dispararon %d", deploys)
	}
}

func TestWebhookSinFirmaRechazada(t *testing.T) {
	deploys := 0
	h := handlerDePrueba("secreto", &deploys)
	// Sin secreto en el postWebhook -> no se manda X-Gitea-Signature.
	req := httptest.NewRequest("POST", "/hook", strings.NewReader(pushBody))
	req.Header.Set("X-Gitea-Event", "push")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("sin firma = %d, quiero 401", rec.Code)
	}
}

func TestWebhookSinSecretoRechazada(t *testing.T) {
	deploys := 0
	// Sitio sin secreto configurado.
	h := handlerDePrueba("", &deploys)
	rec := postWebhook(t, h, "secreto", "push", pushBody)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("sitio sin secreto = %d, quiero 401: con clave vacía cualquiera firma", rec.Code)
	}
}

// Eventos que no son push: 200 e ignorado, NO 4xx. Si el hook de Gitea está en
// "all events", Gitea manda issues, stars, etc. Devolver error en esos marcaría
// el hook como fallido y Gitea lo desactivaría.
func TestWebhookEventosNoPushSeIgnoran(t *testing.T) {
	deploys := 0
	h := handlerDePrueba("secreto", &deploys)
	for _, ev := range []string{"issues", "star", "release", "create", "delete", "fork", ""} {
		rec := postWebhook(t, h, "secreto", ev, pushBody)
		if rec.Code != http.StatusOK {
			t.Errorf("evento %q = %d, quiero 200 ignorado (un 4xx desactivaría el hook en Gitea)", ev, rec.Code)
		}
	}
	if deploys != 0 {
		t.Errorf("ningún evento no-push debe desplegar, pero hubo %d", deploys)
	}
}

func TestWebhookPayloadInvalidoRechazado(t *testing.T) {
	deploys := 0
	h := handlerDePrueba("secreto", &deploys)
	for _, body := range []string{`{roto`, `null`, ``} {
		rec := postWebhook(t, h, "secreto", "push", body)
		if rec.Code == http.StatusAccepted {
			t.Errorf("cuerpo %q no debe aceptarse: %d", body, rec.Code)
		}
	}
	if deploys != 0 {
		t.Errorf("deploys = %d, quiero 0", deploys)
	}
}

// El ataque de replay: la firma prueba que alguien con el secreto firmó ESOS
// bytes, pero no que sean recientes. Reenviar un payload capturado sigue dando una
// firma válida. Aquí se documenta el límite: la defensa es que cada push con un
// 'after' repetido no redespliega.
func TestWebhookReplayDePayloadValido(t *testing.T) {
	deploys := 0
	h := handlerDePrueba("secreto", &deploys)
	// El primer push se acepta.
	rec := postWebhook(t, h, "secreto", "push", pushBody)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("primer push = %d", rec.Code)
	}
	// Reenviar el MISMO cuerpo: la firma sigue siendo válida porque el secreto
	// y los bytes son los mismos. Esto es inherente a HMAC.
	rec2 := postWebhook(t, h, "secreto", "push", pushBody)
	if rec2.Code != http.StatusAccepted {
		t.Errorf("el replay tiene firma válida, status = %d", rec2.Code)
	}
	// Por eso el handler REAL (no este de prueba) compara el 'after' con el del
	// último deploy y responde 200 sin redesplegar. Este test deja el límite
	// documentado; la defensa está en el handler de producción.
	t.Log("HMAC no protege contra replay: la defensa es ignorar 'after' repetidos")
}
