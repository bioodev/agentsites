package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"
)

// crearTokenCon pide un token con las opciones dadas y devuelve su valor.
func crearTokenCon(t *testing.T, s *Server, cuerpo string) string {
	t.Helper()
	rec := con(s, testToken, "POST", "/api/v1/tokens", cuerpo)
	quiero(t, rec, http.StatusCreated)
	var out struct{ Token string }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Token
}

func TestTokenRestringidoSoloVeSusSitios(t *testing.T) {
	s := newTestServerFull(t)
	crearSitio(t, s, "propio")
	crearSitio(t, s, "ajeno")
	tk := crearTokenCon(t, s, `{"name":"agente","sites":["propio","futuro"]}`)

	rec := con(s, tk, "GET", "/api/v1/sites", "")
	quiero(t, rec, 200)
	if c := rec.Body.String(); !strings.Contains(c, `"propio"`) || strings.Contains(c, `"ajeno"`) {
		t.Fatalf("lista = %s", c)
	}

	for _, c := range []struct{ metodo, ruta, cuerpo string }{
		{"GET", "/api/v1/sites/ajeno", ""},
		{"GET", "/api/v1/sites/ajeno/versions", ""},
		{"GET", "/api/v1/sites/ajeno/deployments", ""},
		{"POST", "/api/v1/sites/ajeno/deploy", ""},
		{"POST", "/api/v1/sites/ajeno/upload", ""},
		{"POST", "/api/v1/sites/ajeno/rollback", `{"version":1}`},
		{"GET", "/api/v1/sites/no-existe", ""},
		{"POST", "/api/v1/sites", `{"slug":"otro","source_type":"upload"}`},
	} {
		if rec := con(s, tk, c.metodo, c.ruta, c.cuerpo); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s = %d, quiero 403", c.metodo, c.ruta, rec.Code)
		}
	}
	quiero(t, con(s, tk, "GET", "/api/v1/sites/propio", ""), 200)
	quiero(t, con(s, tk, "POST", "/api/v1/sites", `{"slug":"futuro","source_type":"upload"}`), 201)
}

func TestTokenRestringidoNoLeeDeploysAjenos(t *testing.T) {
	s := newTestServerFull(t)
	crearSitio(t, s, "ajeno")
	rec := subir(t, s, testToken, "ajeno", map[string]string{"index.html": "x"})
	quiero(t, rec, 201)
	id := idDeploy(t, rec)
	tk := crearTokenCon(t, s, `{"name":"agente","sites":["propio"]}`)
	for _, ruta := range []string{"", "/logs"} {
		quiero(t, con(s, tk, "GET", fmt.Sprintf("/api/v1/deployments/%d%s", id, ruta), ""), 403)
	}
}

func TestTokenConCaducidad(t *testing.T) {
	s := newTestServerFull(t)
	futuro := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	tk := crearTokenCon(t, s, `{"name":"agente","expires_at":"`+futuro+`"}`)
	quiero(t, con(s, tk, "GET", "/api/v1/sites", ""), 200)
	rec := do(t, s, "GET", "/api/v1/tokens", nil)
	if !strings.Contains(rec.Body.String(), `"expires_at":"`+futuro+`"`) {
		t.Fatalf("lista = %s", rec.Body.String())
	}
	for _, cuerpo := range []string{
		`{"name":"a","expires_at":"2020-01-01T00:00:00Z"}`,
		`{"name":"a","expires_at":"mañana"}`,
		`{"name":"a","sites":["NO VALE"]}`,
		`{"name":"admin"}`,
		// Un campo mal escrito no puede dar un token sin restricciones.
		`{"name":"a","site":["propio"]}`,
	} {
		if rec := con(s, testToken, "POST", "/api/v1/tokens", cuerpo); rec.Code != 400 {
			t.Errorf("%s = %d, quiero 400", cuerpo, rec.Code)
		}
	}
}

func TestAuditoriaEnDeploysYLog(t *testing.T) {
	s := newTestServerFull(t)
	var salida bytes.Buffer
	s.log = slog.New(slog.NewTextHandler(&salida, nil))

	agente := crearToken(t, s, "agente")
	quiero(t, con(s, agente, "POST", "/api/v1/sites", `{"slug":"sitio","source_type":"upload"}`), 201)
	rec := subir(t, s, agente, "sitio", map[string]string{"index.html": "x"})
	quiero(t, rec, 201)
	id := idDeploy(t, rec)

	rec = do(t, s, "GET", fmt.Sprintf("/api/v1/deployments/%d", id), nil)
	if !strings.Contains(rec.Body.String(), `"actor":"agente"`) {
		t.Fatalf("deploy = %s", rec.Body.String())
	}
	rec = do(t, s, "GET", fmt.Sprintf("/api/v1/deployments/%d/logs", id), nil)
	if !strings.Contains(rec.Body.String(), "agente") {
		t.Fatalf("log del deploy = %s", rec.Body.String())
	}

	quiero(t, con(s, agente, "POST", "/api/v1/sites/sitio/rollback", `{"version":1}`), 200)
	quiero(t, do(t, s, "POST", "/api/v1/sites/sitio/webhook-secret", nil), 200)
	quiero(t, do(t, s, "DELETE", "/api/v1/tokens/agente", nil), 204)
	quiero(t, do(t, s, "DELETE", "/api/v1/sites/sitio", nil), 204)

	registro := salida.String()
	for _, quiere := range []string{
		`accion=token.crear actor=admin objetivo=agente`,
		`accion=sitio.crear actor=agente objetivo=sitio`,
		`accion=sitio.subir actor=agente objetivo=sitio`,
		`accion=sitio.rollback actor=agente objetivo=sitio`,
		`accion=secreto.rotar actor=admin objetivo=sitio`,
		`accion=token.revocar actor=admin objetivo=agente`,
		`accion=sitio.borrar actor=admin objetivo=sitio`,
	} {
		if !strings.Contains(registro, quiere) {
			t.Errorf("falta %q en el log:\n%s", quiere, registro)
		}
	}
	if strings.Contains(registro, agente) || strings.Contains(registro, "whsec_") {
		t.Error("el log de auditoría contiene un secreto")
	}
}
