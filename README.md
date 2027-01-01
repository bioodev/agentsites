# 🛰️ AgentSites

![Go](https://img.shields.io/badge/Go-1.27-blue?logo=go) ![Caddy](https://img.shields.io/badge/Caddy-2.11-blue) ![SQLite](https://img.shields.io/badge/SQLite-incluido-blue?logo=sqlite) ![Docker](https://img.shields.io/badge/Docker-compose-blue?logo=docker) ![Licencia](https://img.shields.io/badge/licencia-AGPL--3.0-blue)

> Un servidor ligero y autocontenido para que tus agentes de IA publiquen sitios estáticos, sin entregarles las llaves.

![Arquitectura: una persona, un agente o Gitea publican por la API, que crea una versión nueva; Caddy la sirve, con un túnel opcional para exponerla](docs/img/arquitectura.png)

## ✨ Qué incluye

- **Ligero:** unos 25 MB de RAM entre los dos contenedores, en reposo.
- **Autocontenido:** SQLite incluido, sin base de datos externa ni paso de compilación.
- **Rápido:** en un equipo local, publicar un sitio de 2 MB tomó alrededor de un segundo.
- **[Skill para agentes](skill/SKILL.md):** les enseña a publicar, exponer por un túnel y apagar, pidiendo permiso.
- **Un token por agente**, revocable, con caducidad y limitado a los sitios que elijas.
- **Publicar sin compilar:** se sube una carpeta o un zip, o se despliega desde Gitea.
- **Versiones:** cada publicación es un cambio atómico; si falla, sigue la anterior, y se puede volver atrás.
- **Filtro:** no publica claves, `CLAUDE.md`, `AGENTS.md` ni archivos ocultos, y avisa si ve un posible secreto.
- **Sitios privados** con contraseña.
- **Registro** de qué token publicó cada cosa.

## 🔄 Cómo funciona

Cada sitio se sirve en `/<nombre>/`. Publicar crea una versión nueva y mueve un enlace
`current` de una vez: quien visita nunca ve un estado intermedio.

---

## ⚙️ Requisitos

| | Qué | Para qué |
|---|---|---|
| 🐳 | Docker con Compose | Levantar el servicio |
| 🐍 | Python 3 | El comando `agentsites` |
| 🌐 | Un túnel, un proxy o un dominio propio | Solo para exponerlo fuera de tu equipo |
| 🔑 | Un token de Gitea de solo lectura | Solo si publicas desde Gitea |

## 📥 Instalación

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

## 🌎 Exponerlo con un túnel

Un túnel le da una dirección pública sin abrir puertos ni configurar el router.

**Dirección al azar, para mostrar algo un rato.** No pide cuenta ni clave:

```bash
export AGENTSITES_TRAS_CLOUDFLARE=si
docker compose --profile tunel up -d
docker compose logs tunel | grep -o 'https://[a-z0-9-]*\.trycloudflare\.com' | tail -1
```

Tu sitio queda en `<esa dirección>/<nombre>/`. Publica contra `http://localhost:8080`, como
siempre. Al terminar:

```bash
docker compose --profile tunel down
```

Los [túneles rápidos](https://developers.cloudflare.com/tunnel/get-started/quick-tunnels/) no
garantizan disponibilidad, cambian de dirección cada vez y admiten hasta 200 peticiones a la vez.

**Tu propio dominio** (no probado en este ejemplo). Crea el túnel en el panel de Cloudflare, con `http://caddy:80` como
servicio, y entrega solo el **token de ese túnel**:

```bash
export AGENTSITES_TRAS_CLOUDFLARE=si
export TUNNEL_TOKEN=...          # no uses un token de la API con permiso sobre tu DNS
export AGENTSITES_BASE_URL=https://sitios.tudominio.com
docker compose --profile tunel-propio up -d
```

**Otros túneles** (Tunnelmole, ngrok, frp, zrok) pueden apuntar a `http://localhost:8080`. No se
han probado.

Antes de exponerlo:

- Los sitios son **públicos**: una dirección al azar no es un secreto. Usa `agentsites privado` si hace falta.
- La administración también queda accesible, protegida por el token.
- Sin `AGENTSITES_TRAS_CLOUDFLARE=si`, el límite de intentos cuenta la IP de quien se conecta a
  Caddy: detrás de otro proxy o túnel, todos los visitantes comparten el mismo contador.
- Si un agente levanta el servidor, **tiene la clave de administrador**. Úsalo así solo para algo desechable.

## 🔒 HTTPS

| Cómo lo expones | Quién pone el certificado | Qué definir |
|---|---|---|
| Túnel de Cloudflare | Cloudflare | `AGENTSITES_TRAS_CLOUDFLARE=si` |
| Proxy con Cloudflare delante | Cloudflare | `AGENTSITES_TRAS_CLOUDFLARE=si` |
| Otro proxy (Traefik, el de tu plataforma) | El proxy | Nada |
| Directo a internet | Caddy, automático | Dominio y puertos |

Directo a internet, con el dominio apuntando a tu servidor y los puertos 80 y 443 abiertos:

```bash
export AGENTSITES_DOMINIO=sitios.tudominio.com
export AGENTSITES_BASE_URL=https://sitios.tudominio.com
export AGENTSITES_PUERTO=80 AGENTSITES_PUERTO_TLS=443
docker compose up -d --build
```

Caddy [obtiene y renueva el certificado](https://caddyserver.com/docs/automatic-https). Se ha
probado con `localhost` y un certificado propio; la emisión de un certificado público no.

## 📦 En un servidor: Dokploy, Coolify u otro

El mismo `docker-compose.yml` sirve como aplicación de tipo Compose desde tu repositorio:

1. Define `AGENTSITES_API_TOKEN` y `AGENTSITES_BASE_URL` (tu dirección con `https`) en las variables de la plataforma.
2. Asigna el dominio al servicio **`caddy`**, puerto **80**. El servicio `api` no lleva dominio.
3. Si el puerto 8080 del servidor está ocupado, cambia `AGENTSITES_PUERTO`.

Guías: [Dokploy](https://docs.dokploy.com/docs/core/docker-compose/domains) y
[Coolify](https://coolify.io/docs/applications/builds/docker-compose). Este archivo se ha probado
con Docker Compose en un equipo local; **no** en Dokploy ni en Coolify.

## 🔧 Configuración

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

## 🚀 Uso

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

## 🤖 Skill para agentes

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

## 🔌 Endpoints

El contrato completo está en [`internal/httpapi/openapi.yaml`](internal/httpapi/openapi.yaml). Con
`AGENTSITES_DOCS=true` se sirve en `/docs`; viene apagado.

## 🧪 Pruebas

```bash
go test ./...
python3 -m unittest discover -s scripts -p 'test_*.py'
./scripts/probar-compose.sh        # levanta un laboratorio con Docker
./scripts/probar-ejemplo.sh        # https e IP del docker-compose.yml
```

Las pruebas `*_adversario_test.go` intentan romper el acceso, el webhook y la publicación.

## ⚠️ Limitaciones

- **Todos los sitios comparten origen.** Un sitio hostil puede leer con JavaScript otro del mismo
  dominio, incluso uno privado que el visitante ya abrió. No publiques contenido sensible junto a
  contenido que no controlas.
- El webhook automático solo entiende a Gitea; desde otra plataforma, su CI puede subir un zip.
- El límite de intentos usa la IP de quien se conecta a Caddy; la de Cloudflare, solo con
  `AGENTSITES_TRAS_CLOUDFLARE=si`.
- Un token de agente sin límite de sitios puede publicar en cualquiera.
- Solo sitios ya compilados; los symlinks no se publican.
- No tiene panel web ni servidor MCP.

## 🗂️ Estructura

```text
cmd/        ← el servicio
internal/   ← API, acceso, publicación, Gitea y base de datos
deploy/     ← Dockerfiles, Caddyfile y compose
scripts/    ← comando agentsites y pruebas
skill/      ← instrucciones para agentes
docs/       ← diagramas (generados con Trama)
```

---

## 🗺️ Pendiente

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

## ⚖️ Licencia

[AGPL-3.0-or-later](LICENSE): puedes usarlo, modificarlo y autoalojarlo libremente; si lo ofreces a terceros por red debes publicar el código de tu versión. Para usos cerrados hay licencia comercial: ver [COMMERCIAL.md](COMMERCIAL.md). Contribuciones: [CONTRIBUTING.md](CONTRIBUTING.md). Las versiones anteriores al 2026-12-31 siguen bajo MIT.

Usa [Caddy](https://caddyserver.com) y [SQLite](https://sqlite.org); atribuciones en [NOTICE](NOTICE).

## 👤 Autoría

Proyecto de Enrique Fernández Mora (@bioodev). Se escribió con agentes de IA, bajo su dirección.
