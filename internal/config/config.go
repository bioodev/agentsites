// Package config carga la configuración de AgentSites desde el entorno y la valida
// al arrancar. Un valor inválido es un fallo de arranque, no un default silencioso:
// un servicio que despliega sitios no puede operar a medias.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// MinTokenLen es la longitud mínima del token de la API. Un token corto se puede
// adivinar por fuerza bruta; 32 caracteres son 256 bits de entropía.
const MinTokenLen = 32

// Config es la configuración completa del servicio. Los campos con `env` son los
// únicos que se leen del entorno; el resto son derivados.
type Config struct {
	Addr     string `env:"AGENTSITES_ADDR"      default:":8080"`
	BaseURL  string `env:"AGENTSITES_BASE_URL"  default:"http://localhost:8080"`
	SitesDir string `env:"AGENTSITES_SITES_DIR" default:"/srv/sites"`
	DBPath   string `env:"AGENTSITES_DB"        default:"/data/agentsites.db"`

	APIToken string `env:"AGENTSITES_API_TOKEN" required:"true" secret:"true"`

	GiteaToken  string `env:"AGENTSITES_GITEA_TOKEN"  secret:"true"`
	GiteaUser   string `env:"AGENTSITES_GITEA_USER"`
	GiteaWebURL string `env:"AGENTSITES_GITEA_WEB_URL" default:"https://gitea.example.com"`

	// Deny suma patrones a la lista de lo que no se publica (ver
	// deploy.ListaExclusion, que también los valida al arrancar).
	Deny string `env:"AGENTSITES_DENY"`

	// DocsEnabled publica /docs y /openapi.yaml. Apagado por
	// defecto: la referencia de la API no necesita estar expuesta.
	DocsEnabled bool `env:"AGENTSITES_DOCS" default:"false"`

	MaxUploadBytes int64         `env:"AGENTSITES_MAX_UPLOAD_MB" default:"512"`
	MaxSiteBytes   int64         `env:"AGENTSITES_MAX_SITE_MB"   default:"2048"`
	MaxFileBytes   int64         `env:"AGENTSITES_MAX_FILE_MB"   default:"20"`
	Retention      time.Duration `env:"AGENTSITES_RETENTION"     default:"2160h"` // 90 días
	WebhookMaxBody int64         `env:"AGENTSITES_WEBHOOK_MAX_BODY_MB" default:"2"`
}

// ErrMissingToken se devuelve cuando no hay token de API. Se distingue del error
// genérico porque es la causa más común de un arranque fallido y la que hay que
// nombrar en el mensaje.
var ErrMissingToken = errors.New("AGENTSITES_API_TOKEN no definido")

// Load lee el entorno del proceso y devuelve la configuración validada.
func Load() (*Config, error) {
	return loadFrom(os.LookupEnv)
}

// loadFrom es la versión testeable: recibe el lookup en vez de tocar os.Environ.
func loadFrom(lookup func(string) (string, bool)) (*Config, error) {
	c := &Config{}

	str := func(key, def string) string {
		if v, ok := lookup(key); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
		return def
	}

	c.Addr = str("AGENTSITES_ADDR", ":8080")
	c.BaseURL = strings.TrimRight(str("AGENTSITES_BASE_URL", "http://localhost:8080"), "/")
	c.SitesDir = str("AGENTSITES_SITES_DIR", "/srv/sites")
	c.DBPath = str("AGENTSITES_DB", "/data/agentsites.db")
	c.APIToken = str("AGENTSITES_API_TOKEN", "")
	c.GiteaToken = str("AGENTSITES_GITEA_TOKEN", "")
	c.GiteaUser = str("AGENTSITES_GITEA_USER", "")
	c.GiteaWebURL = strings.TrimRight(str("AGENTSITES_GITEA_WEB_URL", "https://gitea.example.com"), "/")
	c.Deny = str("AGENTSITES_DENY", "")

	var err error
	if raw := str("AGENTSITES_DOCS", "false"); raw != "" {
		if c.DocsEnabled, err = strconv.ParseBool(raw); err != nil {
			return nil, fmt.Errorf("AGENTSITES_DOCS debe ser true o false, es %q", raw)
		}
	}
	if c.MaxUploadBytes, err = intEnv(lookup, "AGENTSITES_MAX_UPLOAD_MB", 512); err != nil {
		return nil, err
	}
	if c.MaxSiteBytes, err = intEnv(lookup, "AGENTSITES_MAX_SITE_MB", 2048); err != nil {
		return nil, err
	}
	if c.MaxFileBytes, err = intEnv(lookup, "AGENTSITES_MAX_FILE_MB", 20); err != nil {
		return nil, err
	}
	if c.WebhookMaxBody, err = intEnv(lookup, "AGENTSITES_WEBHOOK_MAX_BODY_MB", 2); err != nil {
		return nil, err
	}
	if c.Retention, err = durEnv(lookup, "AGENTSITES_RETENTION", 90*24*time.Hour); err != nil {
		return nil, err
	}

	// Los tres ajustes que se validan de verdad.
	c.MaxUploadBytes *= 1 << 20
	c.MaxSiteBytes *= 1 << 20
	c.MaxFileBytes *= 1 << 20
	c.WebhookMaxBody *= 1 << 20

	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// Validate comprueba las invariantes que, si fallan, producen un servicio que parece
// funcionar pero no puede hacer su trabajo.
func (c *Config) Validate() error {
	if c.APIToken == "" {
		return ErrMissingToken
	}
	if len(c.APIToken) < MinTokenLen {
		return fmt.Errorf("AGENTSITES_API_TOKEN tiene %d caracteres, mínimo %d",
			len(c.APIToken), MinTokenLen)
	}
	if !strings.HasPrefix(c.BaseURL, "http://") && !strings.HasPrefix(c.BaseURL, "https://") {
		return fmt.Errorf("AGENTSITES_BASE_URL inválida: %q", c.BaseURL)
	}
	if c.MaxFileBytes > c.MaxSiteBytes {
		return fmt.Errorf("AGENTSITES_MAX_FILE_MB (%d MB) no puede superar AGENTSITES_MAX_SITE_MB (%d MB)",
			c.MaxFileBytes>>20, c.MaxSiteBytes>>20)
	}
	// No se valida MaxSiteBytes contra MaxUploadBytes: miden cosas distintas.
	// MaxUploadBytes acota el zip *subido* por la API; MaxSiteBytes acota lo que queda
	// en disco. Un clon de Gitea puede ocupar mucho más que cualquier zip, así que
	// exigir site <= upload rechazaría configuraciones legítimas.
	//
	// La protección contra un zip bomba (comprimido pequeño, expandido enorme) NO es
	// esta comparación: es medir el tamaño real mientras se extrae en deploy/upload.go
	// y abortar al superar MaxSiteBytes.
	if c.Retention <= 0 {
		return errors.New("AGENTSITES_RETENTION debe ser positivo")
	}
	if c.SitesDir == "" {
		return errors.New("AGENTSITES_SITES_DIR vacío")
	}
	return nil
}

func intEnv(lookup func(string) (string, bool), key string, def int64) (int64, error) {
	raw, ok := lookup(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return def, nil
	}
	v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s no es un número entero: %q", key, raw)
	}
	if v <= 0 {
		return 0, fmt.Errorf("%s debe ser positivo, es %d", key, v)
	}
	return v, nil
}

func durEnv(lookup func(string) (string, bool), key string, def time.Duration) (time.Duration, error) {
	raw, ok := lookup(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return def, nil
	}
	v, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil {
		return 0, fmt.Errorf("%s no es una duración válida (ej. 720h): %q", key, raw)
	}
	if v <= 0 {
		return 0, fmt.Errorf("%s debe ser positivo, es %s", key, v)
	}
	return v, nil
}
