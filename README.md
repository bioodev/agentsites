<div align="center">

<h1>
  <img src="docs/assets/logo-card.svg" alt="AgentSites" width="380">
</h1>

<p><b>Tus agentes publican. Las llaves siguen contigo.</b></p>

<p>Un servidor ligero y autocontenido para que tus agentes de IA publiquen sitios estáticos,<br>
sin entregarles las llaves. Para quien autoaloja y trabaja con agentes.</p>

<p>
  <a href="go.mod"><img src="https://img.shields.io/badge/Go-1.27-17704A?logo=go&logoColor=white&labelColor=12231A" alt="Go 1.27"></a>
  <a href="https://caddyserver.com"><img src="https://img.shields.io/badge/Caddy-2.11-17704A?logo=caddy&logoColor=white&labelColor=12231A" alt="Caddy 2.11"></a>
  <a href="docker-compose.yml"><img src="https://img.shields.io/badge/Docker-compose-17704A?logo=docker&logoColor=white&labelColor=12231A" alt="Docker Compose"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/licencia-AGPL--3.0-17704A?&labelColor=12231A" alt="Licencia AGPL-3.0"></a>
</p>

<p>
  <a href="#instalación">Instalación</a> ·
  <a href="#uso">Uso</a> ·
  <a href="docs/deployment.md">Despliegue</a> ·
  <a href="docs/README.md">Documentación</a>
</p>

</div>

## Destacados

<table>
<tr>
<td width="50%"><b>🔑 Un token por agente</b><br>Revocable, con caducidad y limitado a los sitios que elijas. Queda registrado qué token publicó cada cosa.</td>
<td width="50%"><b>📤 Publicar sin compilar</b><br>Se sube una carpeta o un zip, o se despliega desde Gitea. En un equipo local, publicar un sitio de 2 MB tomó alrededor de un segundo.</td>
</tr>
<tr>
<td width="50%"><b>🔁 Versiones</b><br>Cada publicación es un cambio atómico; si falla, sigue la anterior, y se puede volver atrás.</td>
<td width="50%"><b>🧱 Filtro y privados</b><br>No publica claves, <code>CLAUDE.md</code>, <code>AGENTS.md</code> ni archivos ocultos, y avisa si ve un posible secreto. Hay sitios privados con contraseña.</td>
</tr>
<tr>
<td width="50%"><b>🪶 Ligero y autocontenido</b><br>Unos 25 MB de RAM entre los dos contenedores, en reposo. SQLite incluido, sin base de datos externa ni paso de compilación.</td>
<td width="50%"><b>🤖 Skill para agentes</b><br><a href="skill/SKILL.md">La skill</a> les enseña a publicar, exponer por un túnel y apagar, pidiendo permiso.</td>
</tr>
</table>

## Cómo funciona

Cada sitio se sirve en `/<nombre>/`. Publicar crea una versión nueva y mueve un enlace
`current` de una vez: quien visita nunca ve un estado intermedio.

![Arquitectura: una persona, un agente o Gitea publican por la API, que crea una versión nueva; Caddy la sirve, con un túnel opcional para exponerla](docs/img/arquitectura.png)

## Requisitos

| Qué | Para qué |
|---|---|
| Docker con Compose | Levantar el servicio |
| Python 3 | El comando `agentsites` |
| Un túnel, un proxy o un dominio propio | Solo para exponerlo fuera de tu equipo |
| Un token de Gitea de solo lectura | Solo si publicas desde Gitea |

## Instalación

Probado en Linux. Este ejemplo deja el servicio en `http://localhost:8080`:

```bash
export AGENTSITES_API_TOKEN=$(openssl rand -hex 32)   # guárdalo: es el de administrador
docker compose up -d --build
curl http://localhost:8080/healthz
```

Instala el comando y publica:

```bash
ln -s "$PWD/scripts/agentsites.py" ~/.local/bin/agentsites
export AGENTSITES_BASE=http://localhost:8080
agentsites publicar mi-sitio ./carpeta
```

Para exponerlo, pon delante un proxy o un túnel con HTTPS y define `AGENTSITES_BASE_URL`
con la dirección pública. El comando solo acepta `http` hacia el propio equipo. Las variables
se pueden dejar en un archivo `.env`; ver [`.env.example`](.env.example).

## Uso

```bash
agentsites publicar mi-sitio ./carpeta          # index.html en la raíz o en dist/
agentsites versiones mi-sitio
agentsites rollback mi-sitio 2
agentsites privado mi-sitio                     # pide la contraseña
```

Para un agente, con el token de administrador:

```bash
agentsites token-crear mi-agente ./token-agente --sitios mi-sitio --dias 90
```

El agente lo usa con `AGENTSITES_TOKEN_FILE=./token-agente`.

### Sin dejar el token en un archivo

Con el llavero del sistema (`secret-tool` en Linux):

```bash
secret-tool store --label="AgentSites mi-agente" service agentsites-agente user mi-agente < token-agente
rm token-agente

AGENTSITES_API_TOKEN="$(secret-tool lookup service agentsites-agente user mi-agente)" \
  agentsites publicar mi-sitio ./carpeta
```

El comando también busca el token de administrador en el llavero (`service agentsites-admin`)
cuando no hay variable ni archivo. **Un agente que corra con tu mismo usuario puede leer tu
llavero**: para separarlos de verdad, ejecútalo con otro usuario, en otra máquina o en un
contenedor.

![Accesos: el administrador puede todo, el agente publica sin administrar y el webhook solo redespliega su sitio](docs/img/accesos.png)

## Skill para agentes

Una skill es un archivo con instrucciones que el agente carga cuando la tarea lo pide.
[`skill/SKILL.md`](skill/SKILL.md) le enseña a:

| Paso | Qué hace el agente |
|---|---|
| 1 | Publica en el servidor que ya exista; no levanta otro |
| 2 | Si no hay ninguno, pregunta antes de levantar uno temporal con Docker |
| 3 | Pide permiso cada vez antes de exponerlo a internet |
| 4 | Apaga el túnel al terminar y no borra sitios sin autorización |

Después puedes pedirle, por ejemplo: «publica la carpeta `demo` y dame un enlace temporal».

Para Claude Code, desde la carpeta del repositorio:

```bash
mkdir -p ~/.claude/skills/agentsites
cp skill/SKILL.md ~/.claude/skills/agentsites/
```

En otros agentes que lean skills o instrucciones en Markdown, copia ese archivo donde las
busquen. Solo se ha escrito pensando en Claude Code y no se ha probado con otros.

## Despliegue

Un túnel da una dirección pública sin abrir puertos; directo a internet, Caddy pone el certificado.
Los pasos para túnel, HTTPS, Dokploy y Coolify están en [docs/deployment.md](docs/deployment.md).

Antes de exponerlo:

- Los sitios son **públicos**: una dirección al azar no es un secreto. Usa `agentsites privado` si hace falta.
- La administración también queda accesible, protegida por el token.
- Sin `AGENTSITES_TRAS_CLOUDFLARE=si`, el límite de intentos cuenta la IP de quien se conecta a
  Caddy: detrás de otro proxy o túnel, todos los visitantes comparten el mismo contador.
- Si un agente levanta el servidor, **tiene la clave de administrador**. Úsalo así solo para algo desechable.

## Configuración

| Variable | Para qué | Por defecto |
|---|---|---|
| `AGENTSITES_API_TOKEN` | Token de administrador (32 caracteres o más) | Obligatoria |
| `AGENTSITES_GITEA_TOKEN` | Clonar repos (`read:repository`) | vacío |
| `AGENTSITES_GITEA_WEB_URL` | Tu Gitea | `https://gitea.example.com` |
| `AGENTSITES_BASE_URL` | Dirección pública | `http://localhost:8080` en el ejemplo |
| `AGENTSITES_DENY` | Más patrones que no publicar; `!patrón` quita uno | vacío |
| `AGENTSITES_DOMINIO` | Con un dominio, Caddy sirve `https` | `:80` |
| `AGENTSITES_TRAS_CLOUDFLARE` | `si` para creer la IP que informa Cloudflare | `no` |
| `AGENTSITES_PUERTO`, `AGENTSITES_PUERTO_TLS` | Dónde escucha en tu equipo | `127.0.0.1:8080` y `:8443` |
| `AGENTSITES_ORIGEN_PERMITIDO` | Expresión regular sobre `X-Real-Ip`: quién puede llegar | todos |
| `AGENTSITES_MAX_SITE_MB` | Cuota por sitio | `2048` |
| `AGENTSITES_MAX_FILE_MB` | Cuota por archivo | `20` |
| `AGENTSITES_MAX_UPLOAD_MB` | Tamaño del zip | `512` |

## Endpoints

El contrato completo está en [`internal/httpapi/openapi.yaml`](internal/httpapi/openapi.yaml). Con
`AGENTSITES_DOCS=true` se sirve en `/docs`; viene apagado.

## Pruebas

```bash
go test ./...
python3 -m unittest discover -s scripts -p 'test_*.py'
./scripts/probar-compose.sh        # levanta un laboratorio con Docker
./scripts/probar-ejemplo.sh        # https e IP del docker-compose.yml
```

Las pruebas `*_adversario_test.go` intentan romper el acceso, el webhook y la publicación.

## Límites

- **Todos los sitios comparten origen.** Un sitio hostil puede leer con JavaScript otro del mismo
  dominio, incluso uno privado que el visitante ya abrió. No publiques contenido sensible junto a
  contenido que no controlas.
- El webhook automático solo entiende a Gitea; desde otra plataforma, su CI puede subir un zip.
- El límite de intentos usa la IP de quien se conecta a Caddy; la de Cloudflare, solo con
  `AGENTSITES_TRAS_CLOUDFLARE=si`.
- Un token de agente sin límite de sitios puede publicar en cualquiera.
- Solo sitios ya compilados; los symlinks no se publican.
- No tiene panel web ni servidor MCP.

## Estructura

```text
cmd/        ← el servicio
internal/   ← API, acceso, publicación, Gitea y base de datos
deploy/     ← Dockerfiles, Caddyfile y compose
scripts/    ← comando agentsites y pruebas
skill/      ← instrucciones para agentes
docs/       ← despliegue, identidad y diagramas (generados con Trama)
```

## Pendiente

Ideas anotadas, sin fecha. Se harán si alguien las necesita.

- Script para publicar desde tu equipo sin Docker, con túnel (Linux primero).
- Imágenes ya compiladas en GHCR, publicadas por un workflow con cada tag, para no construir al
  instalar; junto con CI (`go vet`, pruebas y `govulncheck`).
- Comando `agentsites` en Go (hoy es un script de Python): subcomandos en el mismo binario,
  releases para Linux, macOS y Windows, e instalador con `curl` que también instale la skill.
  Debe conservar nombres, flags y mensajes, porque la skill depende de ellos.
- Un solo ejecutable que también muestre los sitios.
- Un origen por sitio, para aislarlos entre sí.
- Aviso automático desde GitHub y GitLab.
- Servidor MCP.

## Autoría y licencia

Proyecto de Enrique Fernández Mora (@bioodev). Se escribió con agentes de IA, bajo su dirección.

[AGPL-3.0-or-later](LICENSE): puedes usarlo, modificarlo y autoalojarlo libremente; si lo ofreces a terceros por red debes publicar el código de tu versión. Para usos cerrados hay licencia comercial: ver [COMMERCIAL.md](COMMERCIAL.md). Contribuciones: [CONTRIBUTING.md](CONTRIBUTING.md). Las versiones anteriores al 2026-12-31 siguen bajo MIT.

Usa [Caddy](https://caddyserver.com) y [SQLite](https://sqlite.org); atribuciones en [NOTICE](NOTICE).
