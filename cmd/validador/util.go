package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// resolverVariable resuelve ${VAR} y ${VAR:-default} con el entorno. Compose
// admite esas dos formas y las dos aparecen en ficheros reales; sin resolverlas,
// una comprobación de red o puerto compararía el literal contra la realidad y
// daría siempre un falso negativo.
func resolverVariable(s string, getenv func(string) string) string {
	return reVar.ReplaceAllStringFunc(s, func(m string) string {
		// ${VAR} o ${VAR:-default}
		cuerpo := m[2 : len(m)-1]
		if i := strings.Index(cuerpo, ":-"); i >= 0 {
			if v := strings.TrimSpace(getenv(cuerpo[:i])); v != "" {
				return v
			}
			return cuerpo[i+2:]
		}
		if v := strings.TrimSpace(getenv(cuerpo)); v != "" {
			return v
		}
		return m // sin valor: se deja como está
	})
}

var reVar = regexp.MustCompile(`\$\{[^{}]+\}`)

// existeRed comprueba si una red de Docker existe en el host. Es la comprobación
// que evita el fallo más común al desplegar con un compose: declarar una red
// externa que nadie creó. El error de Docker es críptico ("network not found") y
// no dice qué hacer.
func existeRed(nombre string) bool {
	out, err := exec.Command("docker", "network", "ls", "--format", "{{.Name}}").Output()
	if err != nil {
		// Sin docker no se puede comprobar; no es un fallo del compose.
		return true
	}
	for _, linea := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(linea) == nombre {
			return true
		}
	}
	return false
}

func existeDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// dirDelBindMount resuelve una ruta relativa de un bind mount contra el
// directorio del fichero que la declara, que es el contexto de compose.
func dirDelBindMount(fichero, relativo string) string {
	return filepath.Join(filepath.Dir(fichero), relativo)
}

// nombreCorto devuelve solo el nombre del fichero, para los mensajes.
func nombreCorto(p string) string {
	return filepath.Base(p)
}
