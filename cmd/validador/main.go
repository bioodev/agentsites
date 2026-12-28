// validador valida los ficheros YAML del deploy sin el plugin de docker compose.
//
// Existe porque esta máquina no lo tiene (verificado: `docker compose version`
// responde "not a docker command") y porque un compose que no se puede ni leer
// es un compose que nadie despliega. El parser es gopkg.in/yaml.v3, que ya es
// dependencia del proyecto.
//
// Uso: go run ./cmd/validador deploy/docker-compose.yml deploy/.env.example
package main

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

type compose struct {
	Name     string                 `yaml:"name"`
	Services map[string]service     `yaml:"services"`
	Networks map[string]networSpec  `yaml:"networks"`
	Volumes  map[string]interface{} `yaml:"volumes"`
}

type service struct {
	Image       string            `yaml:"image"`
	Build       *build            `yaml:"build"`
	User        string            `yaml:"user"`
	Ports       []string          `yaml:"ports"`
	Expose      []string          `yaml:"expose"`
	Environment map[string]string `yaml:"environment"`
	Volumes     []string          `yaml:"volumes"`
	Networks    redesDeServicio   `yaml:"networks"`
	DependsOn   []string          `yaml:"depends_on"`
	Restart     string            `yaml:"restart"`
	Healthcheck *healthcheck      `yaml:"healthcheck"`
}

// redesDeServicio acepta las dos formas de `networks` que tiene Compose: lista
// (`- edge`) o mapa (`edge: {aliases: [...]}`). Solo importan los nombres.
type redesDeServicio []string

func (r *redesDeServicio) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.SequenceNode:
		var lista []string
		if err := n.Decode(&lista); err != nil {
			return err
		}
		*r = lista
	case yaml.MappingNode:
		var mapa map[string]any
		if err := n.Decode(&mapa); err != nil {
			return err
		}
		*r = nil
		for nombre := range mapa {
			*r = append(*r, nombre)
		}
		sort.Strings(*r) // el mapa no tiene orden: se fija para que el informe sea estable
	default:
		return fmt.Errorf("networks debe ser lista o mapa")
	}
	return nil
}

type build struct {
	Context    string            `yaml:"context"`
	Dockerfile string            `yaml:"dockerfile"`
	Args       map[string]string `yaml:"args"`
}

type healthcheck struct {
	Test     []string `yaml:"test"`
	Interval string   `yaml:"interval"`
	Timeout  string   `yaml:"timeout"`
	Retries  int      `yaml:"retries"`
}

type networSpec struct {
	External bool   `yaml:"external"`
	Name     string `yaml:"name"`
	Internal bool   `yaml:"internal"`
}

var problemas int

func errorf(format string, args ...any) {
	problemas++
	fmt.Printf("  FALLA "+format+"\n", args...)
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "uso: validador <fichero.yaml> [más...]")
		os.Exit(2)
	}

	// 1. El compose de producción.
	for _, ruta := range os.Args[1:] {
		b, err := os.ReadFile(ruta)
		if err != nil {
			errorf("leer %s: %v", ruta, err)
			continue
		}
		fmt.Printf("== %s ==\n", ruta)

		// YAML válido antes que nada: un error de sintaxis hace que todo lo demás
		// no tenga sentido.
		var doc map[string]any
		if err := yaml.Unmarshal(b, &doc); err != nil {
			errorf("YAML inválido: %v", err)
			continue
		}
		fmt.Printf("  PASS  YAML válido (%d claves de primer nivel)\n", len(doc))

		comprobarCompose(ruta, b)
		comprobarVariables(ruta, b)
	}

	if problemas > 0 {
		fmt.Printf("\n%d problema(s)\n", problemas)
		os.Exit(1)
	}
	fmt.Println("\ntodo correcto")
}

func comprobarCompose(ruta string, b []byte) {
	var c compose
	if err := yaml.Unmarshal(b, &c); err != nil {
		errorf("no se puede tipar como compose: %v", err)
		return
	}

	if len(c.Services) == 0 {
		errorf("no declara servicios")
		return
	}
	fmt.Printf("  PASS  %d servicios: %s\n", len(c.Services), nombres(c.Services))

	// Las redes que usa un servicio tienen que existir en networks.
	for nombre, svc := range c.Services {
		for _, red := range svc.Networks {
			if _, ok := c.Networks[red]; !ok {
				errorf("servicio %s usa la red %q, que no está declarada", nombre, red)
			}
		}
	}

	// Una red externa tiene que existir en el host: es el fallo que solo aparece
	// al desplegar.
	//
	// El nombre viene de ${VAR:-default}, y hay que resolverlo antes de
	// comprobar: sin resolver, se compararía el literal "${...}" contra las redes
	// reales y siempre daría "no existe".
	entorno := os.Getenv
	for nombre, red := range c.Networks {
		if !red.External {
			continue
		}
		nombreReal := red.Name
		if nombreReal == "" {
			nombreReal = nombre
		}
		nombreReal = resolverVariable(nombreReal, entorno)
		if existeRed(nombreReal) {
			fmt.Printf("  PASS  red externa %q existe en el host\n", nombreReal)
		} else {
			errorf("red externa %q no existe en el host: créala con "+
				"`docker network create %s` o quítala del compose", nombreReal, nombreReal)
		}
	}

	// Puertos duplicados: dos servicios en el mismo puerto fallan al arrancar y el
	// error ("port is already allocated") no dice cuál es.
	//
	// TCP y UDP cuentan como puertos distintos: "80:80" y "80:80/udp" es el par
	// habitual de HTTP y HTTP/3, y no chocan. Sin esta distinción el validador
	// marcaría como error la configuración estándar de Caddy.
	puertos := map[string]string{}
	for nombre, svc := range c.Services {
		for _, p := range svc.Ports {
			host := p
			proto := "tcp"
			if i := strings.Index(p, "/"); i >= 0 {
				proto = p[i+1:]
				p = p[:i]
			}
			if i := strings.Index(p, ":"); i >= 0 {
				host = p[:i]
			}
			clave := host + "/" + proto
			if owner, ok := puertos[clave]; ok {
				errorf("el puerto %s (%s) lo piden %s y %s", host, proto, owner, nombre)
			}
			puertos[clave] = nombre
		}
	}
	if len(puertos) > 0 {
		fmt.Printf("  PASS  %d puertos, sin conflictos (TCP y UDP se cuentan aparte)\n", len(puertos))
	}

	// Volúmenes: los bind mounts whose ruta relativa debe existir en el contexto.
	for nombre, svc := range c.Services {
		for _, v := range svc.Volumes {
			partes := strings.Split(v, ":")
			if len(partes) < 2 || strings.HasPrefix(partes[0], "/") {
				continue // volumen nombrado o ruta absoluta: no se comprueba
			}
			dir := dirDelBindMount(ruta, partes[0])
			if !existeDir(dir) {
				fmt.Printf("  AVISO bind mount %s de %s: %s aún no existe (se creará)\n",
					partes[0], nombre, dir)
			}
		}
	}
}

func comprobarVariables(ruta string, b []byte) {
	texto := string(b)
	usadas := map[string]bool{}
	for _, m := range regexp.MustCompile(`\$\{(\w+)`).FindAllStringSubmatch(texto, -1) {
		usadas[m[1]] = true
	}
	if len(usadas) == 0 {
		return
	}

	// El .env.example está al lado del compose.
	ejemplo := strings.Replace(ruta, "docker-compose.yml", ".env.example", 1)
	b2, err := os.ReadFile(ejemplo)
	if err != nil {
		errorf("el compose usa %d variables pero no hay %s para documentarlas",
			len(usadas), nombreCorto(ejemplo))
		return
	}

	declaradas := map[string]bool{}
	for _, linea := range strings.Split(string(b2), "\n") {
		t := strings.TrimSpace(linea)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if i := strings.Index(t, "="); i > 0 {
			declaradas[strings.TrimSpace(t[:i])] = true
		}
	}

	var faltan []string
	for v := range usadas {
		if !declaradas[v] {
			faltan = append(faltan, v)
		}
	}
	sort.Strings(faltan)
	if len(faltan) > 0 {
		errorf("variables del compose sin declarar en %s: %s",
			nombreCorto(ejemplo), strings.Join(faltan, ", "))
	} else {
		fmt.Printf("  PASS  las %d variables del compose están declaradas en %s\n",
			len(usadas), nombreCorto(ejemplo))
	}
}

func nombres(m map[string]service) string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}
