package httpapi

import (
	"fmt"
	"strings"
	"testing"
)

func TestLogDelDeployInformaExclusionesYAvisos(t *testing.T) {
	s := newTestServerFull(t)
	crearSitio(t, s, "sitio")
	secreto := "AKIA" + "ABCDEFGHIJKLMNOP"
	rec := subir(t, s, testToken, "sitio", map[string]string{
		"index.html": "x", "CLAUDE.md": "x", "app.js": `k="` + secreto + `"`,
	})
	quiero(t, rec, 201)
	log := do(t, s, "GET", fmt.Sprintf("/api/v1/deployments/%d/logs", idDeploy(t, rec)), nil).Body.String()
	for _, quiere := range []string{"CLAUDE.md", "app.js"} {
		if !strings.Contains(log, quiere) {
			t.Errorf("falta %q en el log:\n%s", quiere, log)
		}
	}
	if strings.Contains(log, secreto) {
		t.Error("el log contiene el secreto")
	}
}
