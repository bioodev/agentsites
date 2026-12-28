# 🛰️ AgentSites

![Go](https://img.shields.io/badge/Go-1.27-blue?logo=go) ![Caddy](https://img.shields.io/badge/Caddy-2.11-blue) ![SQLite](https://img.shields.io/badge/SQLite-incluido-blue?logo=sqlite) ![Docker](https://img.shields.io/badge/Docker-compose-blue?logo=docker) ![Licencia](https://img.shields.io/badge/licencia-MIT-green)

> Deja que tus agentes de IA publiquen sitios estáticos en tu propio servidor, sin entregarles las llaves.

![Arquitectura: una persona, un agente o Gitea publican por la API, que crea una versión nueva; Caddy la sirve](docs/img/arquitectura.png)

## ✨ Qué incluye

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
| 🔑 | Un token de Gitea de solo lectura | Lo exige la configuración; se usa para clonar |
| 🐍 | Python 3 | El comando `agentsites` |
| 🌐 | Un proxy o túnel con HTTPS | Exponerlo fuera de tu red |

## 📥 Instalación

Probado en Linux.

```bash
cp deploy/.env.example deploy/.env      # y completa los valores
openssl rand -hex 32                    # para AGENTSITES_API_TOKEN
docker network create edge
docker compose -f deploy/docker-compose.yml --env-file deploy/.env up -d
```

Queda escuchando en el puerto 80. Para Dokploy está `docker-compose.dokploy.yml`.

Instala el comando e indícale tu servidor:

```bash
ln -s "$PWD/scripts/agentsites.py" ~/.local/bin/agentsites
export AGENTSITES_BASE=https://sites.example.com
```

## 🔧 Configuración

| Variable | Para qué | Por defecto |
|---|---|---|
| `AGENTSITES_API_TOKEN` | Token de administrador (32 caracteres o más) | Obligatoria |
| `AGENTSITES_GITEA_TOKEN` | Clonar repos (`read:repository`) | Obligatoria con compose |
| `AGENTSITES_GITEA_WEB_URL` | Tu Gitea | `https://gitea.example.com` |
| `AGENTSITES_BASE_URL` | Dirección pública | `https://sites.example.com` |
| `AGENTSITES_DENY` | Más patrones que no publicar; `!patrón` quita uno | vacío |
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

![Accesos: el administrador puede todo, el agente publica sin administrar y el webhook solo redespliega su sitio](docs/img/accesos.png)

## 🔌 Endpoints

El contrato completo está en [`internal/httpapi/openapi.yaml`](internal/httpapi/openapi.yaml). Con
`AGENTSITES_DOCS=true` se sirve en `/docs`; viene apagado.

## 🧪 Pruebas

```bash
go test ./...
python3 -m unittest discover -s scripts -p 'test_*.py'
./scripts/probar-compose.sh        # levanta un laboratorio con Docker
```

Las pruebas `*_adversario_test.go` intentan romper el acceso, el webhook y la publicación.

## ⚠️ Limitaciones

- **Todos los sitios comparten origen.** Un sitio hostil puede leer con JavaScript otro del mismo
  dominio, incluso uno privado que el visitante ya abrió. No publiques contenido sensible junto a
  contenido que no controlas.
- El webhook automático solo entiende a Gitea; desde otra plataforma, su CI puede subir un zip.
- El límite de intentos confía en la IP que informa Cloudflare.
- Un token de agente sin límite de sitios puede publicar en cualquiera.
- Solo sitios ya compilados; los symlinks no se publican.
- No tiene panel web ni servidor MCP.

## 🗂️ Estructura

```text
cmd/        ← el servicio y un validador de compose
internal/   ← API, acceso, publicación, Gitea y base de datos
deploy/     ← Dockerfiles, Caddyfile y compose
scripts/    ← comando agentsites y pruebas
docs/       ← diagramas (generados con Trama)
```

---

## ⚖️ Licencia

[MIT](LICENSE). Usa [Caddy](https://caddyserver.com) y [SQLite](https://sqlite.org).

## 👤 Autoría

Proyecto de Enrique Fernández Mora (@bioodev). Se escribió con agentes de IA, bajo su dirección.
