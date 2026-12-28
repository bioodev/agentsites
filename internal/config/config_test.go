package config

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

// goodToken es un token de longitud válida, para aislar cada test de la regla del token.
const goodToken = "0123456789abcdef0123456789abcdef" // 32 chars

func TestLoadDefaults(t *testing.T) {
	c, err := loadFrom(env(map[string]string{"AGENTSITES_API_TOKEN": goodToken}))
	if err != nil {
		t.Fatalf("esperaba config válida, err=%v", err)
	}
	if c.Addr != ":8080" {
		t.Errorf("Addr = %q, quiero \":8080\"", c.Addr)
	}
	if c.MaxUploadBytes != 512<<20 {
		t.Errorf("MaxUploadBytes = %d, quiero %d", c.MaxUploadBytes, int64(512)<<20)
	}
	if c.MaxSiteBytes != 2048<<20 {
		t.Errorf("MaxSiteBytes = %d, quiero %d", c.MaxSiteBytes, int64(2048)<<20)
	}
	if c.MaxFileBytes != 20<<20 {
		t.Errorf("MaxFileBytes = %d, quiero %d", c.MaxFileBytes, int64(20)<<20)
	}
	if c.Retention != 90*24*time.Hour {
		t.Errorf("Retention = %s, quiero 90d", c.Retention)
	}
	if c.SitesDir != "/srv/sites" {
		t.Errorf("SitesDir = %q, quiero /srv/sites", c.SitesDir)
	}
	if c.DBPath != "/data/agentsites.db" {
		t.Errorf("DBPath = %q, quiero /data/agentsites.db", c.DBPath)
	}
}

func TestLoadFailsWithoutToken(t *testing.T) {
	_, err := loadFrom(env(map[string]string{}))
	if !errors.Is(err, ErrMissingToken) {
		t.Fatalf("err = %v, quiero ErrMissingToken", err)
	}
}

func TestLoadFailsWithShortToken(t *testing.T) {
	_, err := loadFrom(env(map[string]string{"AGENTSITES_API_TOKEN": "corto"}))
	if err == nil {
		t.Fatal("un token de 5 caracteres debe rechazarse")
	}
	if !strings.Contains(err.Error(), "mínimo") {
		t.Errorf("el error debe nombrar el mínimo, dice: %v", err)
	}
}

func TestLoadRejectsWhitespaceOnlyToken(t *testing.T) {
	_, err := loadFrom(env(map[string]string{"AGENTSITES_API_TOKEN": "                                "}))
	if !errors.Is(err, ErrMissingToken) {
		t.Fatalf("err = %v, un token de espacios debe tratarse como ausente", err)
	}
}

func TestLoadTrimsAndNormalizesBaseURL(t *testing.T) {
	c, err := loadFrom(env(map[string]string{
		"AGENTSITES_API_TOKEN":     goodToken,
		"AGENTSITES_BASE_URL":      "https://sites.example.com///  ",
		"AGENTSITES_GITEA_WEB_URL": "https://gitea.example.com/",
	}))
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if c.BaseURL != "https://sites.example.com" {
		t.Errorf("BaseURL = %q, sin barras finales", c.BaseURL)
	}
	if c.GiteaWebURL != "https://gitea.example.com" {
		t.Errorf("GiteaWebURL = %q, sin barra final", c.GiteaWebURL)
	}
}

func TestLoadParsesNumericLimits(t *testing.T) {
	c, err := loadFrom(env(map[string]string{
		"AGENTSITES_API_TOKEN":     goodToken,
		"AGENTSITES_MAX_UPLOAD_MB": "10",
		"AGENTSITES_MAX_SITE_MB":   "5",
		"AGENTSITES_MAX_FILE_MB":   "1",
	}))
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if c.MaxUploadBytes != 10<<20 {
		t.Errorf("MaxUploadBytes = %d, quiero %d", c.MaxUploadBytes, int64(10)<<20)
	}
	if c.MaxSiteBytes != 5<<20 {
		t.Errorf("MaxSiteBytes = %d", c.MaxSiteBytes)
	}
	if c.MaxFileBytes != 1<<20 {
		t.Errorf("MaxFileBytes = %d", c.MaxFileBytes)
	}
}

func TestLoadRejectsNonNumericLimit(t *testing.T) {
	_, err := loadFrom(env(map[string]string{
		"AGENTSITES_API_TOKEN":     goodToken,
		"AGENTSITES_MAX_UPLOAD_MB": "mucho",
	}))
	if err == nil {
		t.Fatal("'mucho' no es un número y debe rechazarse")
	}
	if !strings.Contains(err.Error(), "AGENTSITES_MAX_UPLOAD_MB") {
		t.Errorf("el error debe nombrar la variable, dice: %v", err)
	}
}

func TestLoadRejectsZeroOrNegativeLimit(t *testing.T) {
	for _, v := range []string{"0", "-5"} {
		_, err := loadFrom(env(map[string]string{
			"AGENTSITES_API_TOKEN":     goodToken,
			"AGENTSITES_MAX_UPLOAD_MB": v,
		}))
		if err == nil {
			t.Errorf("límite %q debe rechazarse: 0 significaría 'sin límite' y eso nunca es lo que se quiere", v)
		}
	}
}

func TestLoadParsesRetention(t *testing.T) {
	c, err := loadFrom(env(map[string]string{
		"AGENTSITES_API_TOKEN": goodToken,
		"AGENTSITES_RETENTION": "720h",
	}))
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if c.Retention != 30*24*time.Hour {
		t.Errorf("Retention = %s, quiero 720h = 30d", c.Retention)
	}
}

func TestLoadRejectsBadRetention(t *testing.T) {
	for _, v := range []string{"90", "90d", "-1h", "0s"} {
		_, err := loadFrom(env(map[string]string{
			"AGENTSITES_API_TOKEN": goodToken,
			"AGENTSITES_RETENTION": v,
		}))
		if err == nil {
			t.Errorf("retención %q debe rechazarse", v)
		}
	}
}

func TestLoadRejectsBadBaseURL(t *testing.T) {
	_, err := loadFrom(env(map[string]string{
		"AGENTSITES_API_TOKEN": goodToken,
		"AGENTSITES_BASE_URL":  "ftp://sites.example.com",
	}))
	if err == nil {
		t.Fatal("una base URL sin http(s) debe rechazarse")
	}
}

func TestLoadRejectsInvertedLimits(t *testing.T) {
	// Un archivo de 30 MB dentro de un sitio de 10 MB es imposible: el orden importa.
	_, err := loadFrom(env(map[string]string{
		"AGENTSITES_API_TOKEN":   goodToken,
		"AGENTSITES_MAX_FILE_MB": "30",
		"AGENTSITES_MAX_SITE_MB": "10",
	}))
	if err == nil {
		t.Fatal("MAX_FILE_MB > MAX_SITE_MB debe rechazarse")
	}
	if !strings.Contains(err.Error(), "MAX_SITE_MB") {
		t.Errorf("el error debe explicar la relación, dice: %v", err)
	}
}

func TestLoadRejectsSiteLargerThanUploadIsNotAConstraint(t *testing.T) {
	// Un clon de Gitea puede ocupar más que el zip más grande que seacepta por API.
	// Los dos límites miden cosas distintas: el zip subido y lo que queda en disco.
	// Compararlos.rejecta configuraciones legítimas, así que NO se valida esa relación.
	c, err := loadFrom(env(map[string]string{
		"AGENTSITES_API_TOKEN":     goodToken,
		"AGENTSITES_MAX_UPLOAD_MB": "10",
		"AGENTSITES_MAX_SITE_MB":   "100",
	}))
	if err != nil {
		t.Fatalf("site(100MB) > upload(10MB) debe permitirse: miden cosas distintas. err=%v", err)
	}
	if c.MaxSiteBytes != 100<<20 || c.MaxUploadBytes != 10<<20 {
		t.Errorf("los dos límites deben guardarse por separado: site=%d upload=%d",
			c.MaxSiteBytes, c.MaxUploadBytes)
	}
}

func TestTokenNeverAppearsInErrors(t *testing.T) {
	// El token no debe poder filtrarse por un mensaje de error: eso acabaría en los logs.
	token := "secreto-indebido-que-jamas-debe-aparecer"
	_, err := loadFrom(env(map[string]string{
		"AGENTSITES_API_TOKEN":     token,
		"AGENTSITES_MAX_UPLOAD_MB": "mucho",
	}))
	if err == nil {
		t.Fatal("se esperaba un error de número")
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("el token apareció en el error: %v", err)
	}
}

func TestLoadTrimsSiteDir(t *testing.T) {
	c, err := loadFrom(env(map[string]string{
		"AGENTSITES_API_TOKEN": goodToken,
		"AGENTSITES_SITES_DIR": "  /srv/sites  ",
	}))
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if c.SitesDir != "/srv/sites" {
		t.Errorf("SitesDir = %q, quiero sin espacios", c.SitesDir)
	}
}
