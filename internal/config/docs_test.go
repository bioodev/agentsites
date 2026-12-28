package config

import (
	"strings"
	"testing"
)

func TestDocsSeActivaExplicitamente(t *testing.T) {
	for valor, quiere := range map[string]bool{"": false, "false": false, "true": true, "1": true} {
		c, err := loadFrom(func(k string) (string, bool) {
			switch k {
			case "AGENTSITES_API_TOKEN":
				return strings.Repeat("a", MinTokenLen), true
			case "AGENTSITES_DOCS":
				return valor, true
			}
			return "", false
		})
		if err != nil {
			t.Fatalf("%q: %v", valor, err)
		}
		if c.DocsEnabled != quiere {
			t.Errorf("AGENTSITES_DOCS=%q → %v, quiero %v", valor, c.DocsEnabled, quiere)
		}
	}
}
