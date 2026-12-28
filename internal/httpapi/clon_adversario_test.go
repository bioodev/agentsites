package httpapi

import (
	"strings"
	"testing"
)

// Un repo más grande que la cuota no debe terminar de publicarse ni quedar en disco.
func TestAdversarioClonMayorQueLaCuota(t *testing.T) {
	raiz := t.TempDir()
	repoLocal(t, raiz, "gordo.git", map[string]string{
		"index.html": "x", "lleno.bin": strings.Repeat("a", 3<<20),
	}, nil)
	forja := forjaLocal(t, raiz, "")
	s := servidorConForja(t, forja.URL)
	s.service.maxClon = 1 << 20
	quiero(t, do(t, s, "POST", "/api/v1/sites",
		map[string]string{"slug": "gordo", "source_url": forja.URL + "/gordo.git", "subdir": "."}), 201)

	d := desplegarComo(t, s, testToken, "gordo")
	if d["status"] != "failed" || !strings.Contains(d["error"].(string), "supera") {
		t.Fatalf("deploy = %v %v", d["status"], d["error"])
	}
}
