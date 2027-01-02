# Despliegue: túnel, HTTPS y servidor

Cómo sacar AgentSites de tu equipo. La instalación básica y la configuración están en el
[README](../README.md).

## Exponerlo con un túnel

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

## HTTPS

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

## En un servidor: Dokploy, Coolify u otro

El mismo `docker-compose.yml` sirve como aplicación de tipo Compose desde tu repositorio:

1. Define `AGENTSITES_API_TOKEN` y `AGENTSITES_BASE_URL` (tu dirección con `https`) en las variables de la plataforma.
2. Asigna el dominio al servicio **`caddy`**, puerto **80**. El servicio `api` no lleva dominio.
3. Si el puerto 8080 del servidor está ocupado, cambia `AGENTSITES_PUERTO`.

Guías: [Dokploy](https://docs.dokploy.com/docs/core/docker-compose/domains) y
[Coolify](https://coolify.io/docs/applications/builds/docker-compose). Este archivo se ha probado
con Docker Compose en un equipo local; **no** en Dokploy ni en Coolify.
