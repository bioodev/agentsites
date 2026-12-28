package main

import (
	"reflect"
	"sort"
	"testing"

	"gopkg.in/yaml.v3"
)

// Compose acepta `networks` como lista o como mapa (el mapa da alias). El
// validador tiene que sacar los nombres de las dos formas.
func TestRedesDeServicioAceptaListaYMapa(t *testing.T) {
	casos := map[string]string{
		"lista": "networks:\n  - interna\n  - edge\n",
		"mapa":  "networks:\n  interna: {}\n  edge:\n    aliases: [agentsites-api]\n",
	}
	quiero := []string{"edge", "interna"}
	for nombre, yml := range casos {
		var s service
		if err := yaml.Unmarshal([]byte(yml), &s); err != nil {
			t.Errorf("%s: no se decodifica: %v", nombre, err)
			continue
		}
		got := append([]string(nil), s.Networks...)
		sort.Strings(got)
		if !reflect.DeepEqual(got, quiero) {
			t.Errorf("%s: redes = %v, quiero %v", nombre, got, quiero)
		}
	}
}
