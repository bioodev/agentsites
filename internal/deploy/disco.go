package deploy

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// maxVersionEnDisco devuelve el v/N más alto que hay en disco. La base puede ir
// por detrás (restauración de un respaldo, corte entre el rename y el registro) y
// repetir un número haría fallar todas las publicaciones siguientes.
func maxVersionEnDisco(sitio string) int {
	entradas, err := os.ReadDir(filepath.Join(sitio, "v"))
	if err != nil {
		return 0
	}
	mayor := 0
	for _, e := range entradas {
		if n, err := strconv.Atoi(e.Name()); err == nil && n > mayor {
			mayor = n
		}
	}
	return mayor
}

// SinRutas quita la raíz de sitios de un mensaje que va a ver un cliente.
func (d *AgentSites) SinRutas(msg string) string {
	return strings.ReplaceAll(msg, d.root, "…")
}

// LimpiarTemporales borra lo que dejó una muerte brusca: subidas a medias,
// clones y sitios apartados. Solo se llama al arrancar, sin nada en curso.
func (d *AgentSites) LimpiarTemporales() {
	for _, patron := range []string{".upload-*", ".papelera/*", "*/.agentsites/tmp/*"} {
		restos, err := filepath.Glob(filepath.Join(d.root, patron))
		if err != nil {
			continue
		}
		for _, r := range restos {
			_ = os.RemoveAll(r)
		}
	}
}
