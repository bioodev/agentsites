#!/usr/bin/env bash
# Prueba del stack completo: el script de arranque, Caddy sirviendo sitios reales a
# través del symlink, y un despliegue de extremo a extremo.
#
# Usa puertos de laboratorio (18081 HTTP) y un Caddyfile sin dominio, porque en
# esta máquina no hay DNS para sites.example.com ni los puertos 80/443 libres.
# Lo que se prueba es el enrutado por path y el symlink, que es la parte que puede
# fallar. El dominio y los certificados los prueba el despliegue real.
#
#   ./scripts/probar-compose.sh              # stack completo
set -uo pipefail

RAIZ="$(cd "$(dirname "$0")/.." && pwd)"
DEPLOY="$RAIZ/deploy"
LAB="$DEPLOY/lab"

PUERTO=18081
API_URL="http://127.0.0.1:$PUERTO"
PASS=0; FAIL=0
SIN_BUILD=0
[ "${1:-}" = "--sin-build" ] && SIN_BUILD=1
pass() { printf '  PASS  %s\n' "$1"; PASS=$((PASS+1)); }
fail() { printf '  FALLA %s\n        -> %s\n' "$1" "$2"; FAIL=$((FAIL+1)); }

limpiar() {
  docker rm -f lab-api lab-caddy >/dev/null 2>&1
  docker network rm lab_interna >/dev/null 2>&1
  # Los contenedores dejan los bind mounts a nombre de 10001: se borran desde un
  # contenedor, porque el usuario del host no puede y romperían `go test ./...`.
  [ -d "$LAB" ] && docker run --rm -v "$LAB:/lab" alpine:3.25 rm -rf /lab/sites /lab/data /lab/caddy
}

# Crea los sitios de prueba como lo haría la API: el volumen es de su usuario.
en_sitios() {
  docker exec -u 10001:10001 -w /srv/sites lab-api sh -c "$1"
}
trap limpiar EXIT
limpiar

echo "== 0. limpieza del laboratorio =="
mkdir -p "$LAB/sites" "$LAB/data" "$LAB/caddy/data" "$LAB/caddy/config" "$LAB/caddy/logs"
# Dos redes, como en producción: lab_interna (--internal) solo para el api, que
# no publica puertos; lab_edge, la normal, para caddy, que sí los publica.
#
# Se crean aquí y se COMPRUEBAN: docker run acepta un -p sobre un contenedor en
# una red interna y no publica nada, sin avisar (el síntoma es "docker port" vacío
# y connection refused, idéntico al de un Caddy mal configurado).
docker network rm lab_interna lab_edge >/dev/null 2>&1
if ! docker network create lab_interna --internal >/dev/null 2>&1; then
  fail "red lab_interna" "no se pudo crear (¿docker daemon?)"
  exit 1
fi
if ! docker network create lab_edge >/dev/null 2>&1; then
  fail "red lab_edge" "no se pudo crear (¿docker daemon?)"
  exit 1
fi
pass "redes y directorios listos"

echo
echo "== 1. el compose de producción es válido (validador propio, sin plugin) =="
if go run "$RAIZ/cmd/validador" "$DEPLOY/docker-compose.yml" 2>&1 | grep -q "todo correcto"; then
  pass "compose de producción validado"
else
  fail "validador" "$(go run "$RAIZ/cmd/validador" "$DEPLOY/docker-compose.yml" 2>&1 | tail -5)"
fi

echo
echo "== 2. el Caddyfile es válido (caddy validate) =="
if docker run --rm -v "$LAB/Caddyfile.lab:/etc/caddy/Caddyfile:ro" caddy:2.11.9-alpine \
     caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile >/dev/null 2>&1; then
  pass "Caddyfile.lab válido"
else
  fail "Caddyfile" "caddy validate lo rechazó"
fi

# El Caddyfile de producción se valida SIN ACME_EMAIL, que es el caso por defecto
# (la variable vacía en el .env). Poner un email de ejemplo en la prueba daría
# verde con un Caddyfile que en producción no arranca: `email {}` sin argumento es
# sintaxis inválida y Caddy entra en bucle de reinicio (medido al desplegar de
# verdad).
if docker run --rm -v "$DEPLOY/Caddyfile:/etc/caddy/Caddyfile:ro" caddy:2.11.9-alpine \
     caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile >/dev/null 2>&1; then
  pass "Caddyfile de producción válido SIN ACME_EMAIL (el caso real)"
else
  fail "Caddyfile producción" "no arranca con ACME_EMAIL vacío"
  docker run --rm -v "$DEPLOY/Caddyfile:/etc/caddy/Caddyfile:ro" caddy:2.11.9-alpine \
    caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile 2>&1 | grep -oE "Error[^\"]*" | head -2 | sed 's/^/    /'
fi
if docker run --rm -v "$DEPLOY/Caddyfile:/etc/caddy/Caddyfile:ro" -e ACME_EMAIL=real@example.com caddy:2.11.9-alpine \
     caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile >/dev/null 2>&1; then
  pass "Caddyfile de producción válido CON ACME_EMAIL"
else
  fail "Caddyfile con email" "no vale con un email real"
fi

echo
echo "== 3. la imagen =="
# --sin-build reutiliza la imagen existente. Útil al iterar sobre el Caddyfile o el
# script: en esta máquina el build llena el disco (30 GB, y la imagen son 34 MB
# más la caché de capas de ~1,7 GB), y rebuild por cada cambio en un fichero de
# configuración es tiempo y espacio tirados.
if [ "$SIN_BUILD" = "1" ] && docker image inspect agentsites:lab >/dev/null 2>&1; then
  pass "imagen agentsites:lab reutilizada (--sin-build)"
elif docker build -f "$DEPLOY/Dockerfile" --build-arg VERSION=lab -t agentsites:lab "$RAIZ" >/dev/null 2>&1; then
  pass "imagen agentsites:lab construida ($(docker images agentsites:lab --format '{{.Size}}'))"
else
  fail "build" "docker build falló (¿disco lleno? df -h /)"
  docker build -f "$DEPLOY/Dockerfile" --build-arg VERSION=lab -t agentsites:lab "$RAIZ" 2>&1 | tail -5 | sed 's/^/    /'
  exit 1
fi

if docker build -f "$DEPLOY/Dockerfile.caddy" -t agentsites-caddy:lab "$RAIZ" >/dev/null 2>&1; then
  pass "imagen agentsites-caddy:lab construida"
else
  fail "build caddy" "docker build falló"
  exit 1
fi

echo
echo "== 4. arranca el stack (equivalente a docker-compose.lab.yml) =="
docker run -d --name lab-api --user 0:0 --network lab_interna --network-alias agentsites-api \
  --memory 512m \
  -e AGENTSITES_ADDR=":8080" -e AGENTSITES_SITES_DIR=/srv/sites -e AGENTSITES_DB=/data/agentsites.db \
  -e AGENTSITES_BASE_URL="$API_URL" \
  -e AGENTSITES_API_TOKEN="0123456789abcdef0123456789abcdef" \
  -e AGENTSITES_GITEA_TOKEN="${AGENTSITES_TEST_GITEA_TOKEN:-0000000000000000000000000000000000000000}" \
  -e AGENTSITES_GITEA_USER=lab -e AGENTSITES_GITEA_WEB_URL=https://gitea.example.com \
  -v "$LAB/sites:/srv/sites" -v "$LAB/data:/data" \
  agentsites:lab >/dev/null

docker run -d --name lab-caddy --user 0:0 --network lab_edge -p "$PUERTO:8080" \
  -e AGENTSITES_ORIGEN_PERMITIDO='^10\.0\.1\.([2-9]|[1-9][0-9]+)$' \
  --memory 256m \
  -v "$LAB/sites:/srv/sites:ro" \
  -v "$LAB/caddy/data:/data" -v "$LAB/caddy/config:/config" \
  -v "$LAB/Caddyfile.lab:/etc/caddy/Caddyfile:ro" \
  agentsites-caddy:lab >/dev/null

# Caddy va en lab_edge, NO en lab_interna. Una red `internal: true` no tiene puerta
# al host: Docker acepta un `-p` sobre un contenedor que está en ella y no publica
# nada, sin avisar (verificado: `docker port` sale vacío y el host da connection
# refused). Es el mismo reparto que producción: api solo en la interna, caddy en
# edge.
#
# El alias "agentsites-api" va en el CONTENEDOR DEL BACKEND, no en el de caddy. El
# Caddyfile (copia literal del de producción) hace reverse_proxy a
# "agentsites-api:8080", que es el alias de la red en el compose; aquí el contenedor
# se llama lab-api, así que sin ese alias el proxy no resuelve el nombre y cada
# request se queda colgado
# hasta el timeout. El síntoma es status=000 y Caddy subiendo a más de 100 MB de
# RAM por las conexiones esperando (medido).
docker network connect lab_interna lab-caddy

# docker compose config da el compose por bueno aunque los contenedores no se
# vean entre sí. Comprueba lo que NO comprueba compose: que la API esté en la red
# donde está Caddy. Con la API solo en `interna` y Caddy solo en `edge`, todo
# devolvía 502 y el compose pasaba la validación (medido).
api_nets=$(docker inspect -f '{{range $k,$v := .NetworkSettings.Networks}}{{$k}} {{end}}' lab-api 2>/dev/null)
caddy_nets=$(docker inspect -f '{{range $k,$v := .NetworkSettings.Networks}}{{$k}} {{end}}' lab-caddy 2>/dev/null)
compartida=$(comm -12 <(echo "$api_nets" | tr ' ' '\n' | sort -u) <(echo "$caddy_nets" | tr ' ' '\n' | sort -u) | grep -v '^$' | head -1)
if [ -n "$compartida" ]; then
  pass "API y Caddy comparten red ($compartida)"
else
  fail "redes" "API=[$api_nets] Caddy=[$caddy_nets]: no comparten ninguna, agentsites-api:8080 no resolverá"
fi

# Y que el nombre resuelva de verdad, que es lo que falló.
if docker exec lab-caddy sh -c 'wget -qO- -T5 http://agentsites-api:8080/healthz' 2>/dev/null | grep -q .; then
  pass "Caddy alcanza agentsites-api:8080"
else
  fail "proxy" "Caddy no resuelve agentsites-api:8080 (502 en todas las rutas)"
fi

for i in $(seq 1 30); do
  docker exec lab-api agentsites --check >/dev/null 2>&1 && break
  sleep 1
done
if docker exec lab-api agentsites --check >/dev/null 2>&1; then
  pass "el healthcheck del contenedor pasa (agentsites --check, sin curl)"
else
  fail "healthcheck" "no pasa en 30s"; docker logs lab-api 2>&1|tail -8|sed 's/^/    /'; exit 1
fi

# docker run devuelve el id del contenedor aunque no lo pueda arrancar (por ejemplo
# si la red no existe). Comprobar que ambos están realmente "up" convierte un
# fallo de arranque en un diagnóstico, no en 13 pruebas de "status=000".
for c in lab-api lab-caddy; do
  estado=$(docker inspect -f '{{.State.Status}}' "$c" 2>/dev/null || echo "no-existe")
  if [ "$estado" = "running" ]; then
    pass "$c está running"
  else
    fail "$c" "estado=$estado (docker run devolvió id pero no arrancó)"
    docker logs "$c" 2>&1 | tail -6 | sed 's/^/    /'
    exit 1
  fi
done

# Y que Caddy responde de verdad por HTTP, no solo que el proceso existe.
caddy_ok=0
for i in $(seq 1 20); do
  if [ "$(curl -s -o /dev/null -w '%{http_code}' --max-time 3 "$API_URL/" 2>/dev/null)" != "000" ]; then
    caddy_ok=1; break
  fi
  sleep 1
done
if [ "$caddy_ok" = "1" ]; then
  pass "Caddy responde HTTP en el puerto $PUERTO"
else
  fail "Caddy" "no responde HTTP en 20s"
  docker logs lab-caddy 2>&1 | tail -10 | sed 's/^/    /'
  exit 1
fi

echo
echo "== 5. la API responde a través de Caddy =="
for ruta in /healthz /; do
  code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 "$API_URL$ruta")
  [ "$code" = "200" ] && pass "GET $ruta = 200" || fail "GET $ruta" "status=$code"
done
# La documentación está apagada salvo AGENTSITES_DOCS=true, y lo oculto nunca se sirve.
for ruta in /openapi.yaml /docs /pagina1/.env /.papelera/x; do
  code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 "$API_URL$ruta")
  [ "$code" = "404" ] && pass "GET $ruta = 404" || fail "GET $ruta" "status=$code"
done

echo
echo "== 6. la API exige token (Caddy no lo salta) =="
code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 "$API_URL/api/v1/sites")
[ "$code" = "401" ] && pass "/api/v1/sites sin token = 401" || fail "auth" "status=$code, quiero 401"

echo
echo "== 6a. origen permitido (X-Real-Ip la pone el proxy delantero) =="
origen() { curl -s -o /dev/null -w '%{http_code}' --max-time 5 -H "X-Real-Ip: $1" "$API_URL$2"; }
for ruta in /healthz /api/v1/sites /pagina1/ /openapi.yaml /; do
  c=$(origen 192.168.1.14 $ruta); [ "$c" = "403" ] && pass "red local $ruta = 403" || fail "red local $ruta" "status=$c"
done
c=$(origen 10.0.1.1 /healthz); [ "$c" = "403" ] && pass "puerta de enlace de la red = 403" || fail "pasarela" "status=$c"
c=$(origen 10.0.1.32 /healthz); [ "$c" = "200" ] && pass "origen del túnel = 200" || fail "túnel" "status=$c"
c=$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 "$API_URL/healthz"); [ "$c" = "200" ] && pass "sin X-Real-Ip (dentro del stack) = 200" || fail "interno" "status=$c"

echo
echo "== 6b. HSTS, tokens de agente y límite de intentos =="
curl -sI --max-time 5 "$API_URL/healthz" | grep -qi '^strict-transport-security: max-age=31536000' \
  && pass "cabecera HSTS" || fail "HSTS" "falta Strict-Transport-Security"

TMPH=$(mktemp -d)
ADMIN=0123456789abcdef0123456789abcdef
cli() { HOME="$TMPH" AGENTSITES_BASE="$API_URL" AGENTSITES_API_TOKEN="$TOK" python3 "$RAIZ/scripts/agentsites.py" "$@"; }
estado() { curl -s -o /dev/null -w '%{http_code}' --max-time 5 -H "CF-Connecting-IP: $3" -H "Authorization: Bearer $TOK" -X "$1" "$API_URL$2"; }

TOK=$ADMIN
cli token-crear agente "$TMPH/agente" >/dev/null && [ "$(stat -c %a "$TMPH/agente")" = "600" ] \
  && pass "token-crear guarda el token con permisos 600" || fail "token-crear" "sin archivo 600"
cli tokens | grep -q agente && pass "tokens lista a agente" || fail "tokens" "no lo lista"
code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 -H "Authorization: Bearer $ADMIN" \
  -d '{"slug":"prueba","source_type":"upload"}' "$API_URL/api/v1/sites")
[ "$code" = "201" ] && pass "sitio de prueba creado" || fail "crear sitio" "status=$code"
cli rotar-secreto prueba >/dev/null && [ "$(stat -c %a "$TMPH/.config/agentsites/webhooks/prueba.secret")" = "600" ] \
  && pass "rotar-secreto guarda el secreto con permisos 600" || fail "rotar-secreto" "sin archivo 600"

TOK=$(cat "$TMPH/agente" 2>/dev/null)
[ "$(estado GET /api/v1/sites agente)" = "200" ] && pass "el agente lista sitios" || fail "agente" "no entra"
[ "$(estado DELETE /api/v1/sites/prueba agente)" = "403" ] && pass "el agente no borra (403)" || fail "agente borra" "no dio 403"
TOK=$ADMIN
cli token-revocar agente >/dev/null && pass "token-revocar" || fail "token-revocar" "falló"
TOK=$(cat "$TMPH/agente" 2>/dev/null)
[ "$(estado GET /api/v1/sites revocado)" = "401" ] && pass "token revocado = 401" || fail "revocado" "sigue entrando"
TOK=malo
for i in $(seq 1 10); do estado GET /api/v1/sites atacante >/dev/null; done
[ "$(estado GET /api/v1/sites atacante)" = "429" ] && pass "el undécimo fallo = 429" || fail "límite" "sin 429"

echo
echo "== 7. Caddy sirve un sitio a través del symlink current =="
# v1 y v2 tienen el MISMO juego de archivos. Si difieren, la prueba de un
# subarchivo depende de a qué versión apunte el symlink en ese momento, y el
# resultado cambia según el orden (falló las dos veces antes de igualarlos).
en_sitios "mkdir -p pagina1/v/1 pagina1/v/2
echo '<!doctype html><h1>pagina1 version 1</h1>' > pagina1/v/1/index.html
echo 'sub de v1' > pagina1/v/1/sub.txt
echo '<!doctype html><h1>pagina1 version 2</h1>' > pagina1/v/2/index.html
echo 'sub de v2' > pagina1/v/2/sub.txt
ln -s v/1 pagina1/current"

out=$(curl -s --max-time 5 "$API_URL/pagina1/")
[ "$out" = '<!doctype html><h1>pagina1 version 1</h1>' ] \
  && pass "/pagina1/ sirve v/1 a través del symlink" \
  || fail "/pagina1/" "'$(echo "$out"|head -c 50)'"

out=$(curl -s --max-time 5 "$API_URL/pagina1/sub.txt")
[ "$out" = "sub de v1" ] \
  && pass "un archivo de dentro de /current/ se sirve (el rewrite no se come el subpath)" \
  || fail "sub.txt" "'$(echo "$out"|head -c 50)', esperaba 'sub de v1'"

out=$(curl -s --max-time 5 "$API_URL/pagina1/index.html")
[ "$out" = '<!doctype html><h1>pagina1 version 1</h1>' ] \
  && pass "/pagina1/index.html explícito también funciona" \
  || fail "index.html explícito" "'$(echo "$out"|head -c 50)'"

# Un sitio pedido SIN la barra final tiene que REDIRIGIR a la forma con barra.
# Sin esto el navegador se queda en "/pagina1" y resuelve las rutas relativas del
# sitio ("./app.js") contra la raíz del dominio, o sea /app.js: 404 y MIME vacío.
# Medido en producción con un sitio real, que fallaba solo al omitir la barra.
cabeceras=$(curl -sI --max-time 5 "$API_URL/pagina1" | tr -d '\r')
code=$(printf '%s' "$cabeceras" | head -1 | awk '{print $2}')
loc=$(printf '%s' "$cabeceras" | grep -i '^location:' | awk '{print $2}')
if [ "$code" = "308" ] && [ "$loc" = "/pagina1/" ]; then
  pass "/pagina1 sin barra -> 308 a /pagina1/ (sin esto el sitio se rompe)"
else
  fail "redirección sin barra" "status=$code location='$loc', quiero 308 a /pagina1/"
fi

echo
echo "== 8. cambiar el symlink cambia lo que se sirve, sin reiniciar =="
en_sitios "ln -sfn v/2 pagina1/current"; sleep 0.5
out=$(curl -s --max-time 5 "$API_URL/pagina1/")
[ "$out" = '<!doctype html><h1>pagina1 version 2</h1>' ] \
  && pass "tras mover current -> v/2, sirve v/2 (esto es el deploy en vivo)" \
  || fail "swap" "'$(echo "$out"|head -c 50)'"

echo
echo "== 9. aislamiento entre sitios =="
en_sitios "mkdir -p otro/v/1
echo '<!doctype html><h1>otro sitio</h1>' > otro/v/1/index.html
ln -s v/1 otro/current"
out=$(curl -s --max-time 5 "$API_URL/otro/")
[ "$out" = '<!doctype html><h1>otro sitio</h1>' ] && pass "/otro/ sirve lo suyo" || fail "/otro/" "'$out'"

echo
echo "== 10. un sitio inexistente da 404 =="
code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 "$API_URL/noexiste/")
[ "$code" = "404" ] && pass "/noexiste/ = 404" || fail "404" "status=$code"

echo
echo "== 11. no se puede escapar de /srv/sites =="
# El truco clásico: pedir un path con .. para leer la base de datos o el Caddyfile.
for ruta in "/../data/agentsites.db" "/pagina1/../../data/agentsites.db" "/../Caddyfile"; do
  cuerpo=$(curl -s --path-as-is --max-time 5 "$API_URL$ruta")
  if echo "$cuerpo" | grep -qi "SQLite\|caddy\|root:"; then
    fail "escapar $ruta" "se sirvió un archivo de fuera: $(echo "$cuerpo"|head -c 40)"
  else
    pass "$ruta no sirve nada de fuera"
  fi
done

echo
echo "== 12. los temporales de un deploy en curso no se sirven =="
en_sitios "mkdir -p pagina1/.agentsites/tmp/build-1
echo secreto-temporal > pagina1/.agentsites/tmp/build-1/index.html"
cuerpo=$(curl -s --max-time 5 "$API_URL/pagina1/.agentsites/tmp/build-1/index.html")
echo "$cuerpo" | grep -q "secreto-temporal" \
  && fail ".agentsites" "SE SIRVE un temporal: un deploy en curso queda expuesto" \
  || pass ".agentsites no se sirve (ni a través de current)"

echo
echo "== 13. headers de caché =="
# El index se sirve en la raíz del sitio; el asset tiene que EXISTIR en disco,
# o el 404 llega sin las cabeceras del file_server y la prueba no mide nada.
en_sitios "echo 'console.log(1)' > pagina1/v/2/app.abc123.js
echo 'body{}' > pagina1/v/2/estilo.9f8e7d.css
echo 'self.addEventListener(0,0)' > pagina1/v/2/sw.js
echo '{}' > pagina1/v/2/manifest.webmanifest"

h=$(curl -sI --max-time 5 "$API_URL/pagina1/index.html" | grep -i '^cache-control' | tr -d '\r')
echo "$h" | grep -qi "no-cache" && pass "index.html: $h" || fail "caché index" "$h (sin cabecera)"

h=$(curl -sI --max-time 5 "$API_URL/pagina1/" | grep -i '^cache-control' | tr -d '\r')
echo "$h" | grep -qi "no-cache" && pass "raíz del sitio: $h" || fail "caché raíz" "$h (sin cabecera)"

h=$(curl -sI --max-time 5 "$API_URL/pagina1/sw.js" | grep -i '^cache-control' | tr -d '\r')
echo "$h" | grep -qi "no-cache" && pass "sw.js: $h" || fail "caché sw.js" "$h (sin cabecera)"

h=$(curl -sI --max-time 5 "$API_URL/pagina1/manifest.webmanifest" | grep -i '^cache-control' | tr -d '\r')
echo "$h" | grep -qi "no-cache" && pass "manifest.webmanifest: $h" || fail "caché manifest" "$h (sin cabecera)"

h=$(curl -sI --max-time 5 "$API_URL/pagina1/app.abc123.js" | grep -i '^cache-control' | tr -d '\r')
[ -n "$h" ] && pass "asset .js: $h" || echo "  AVISO  el .js no lleva Cache-Control (cosmético: el navegador lo revalida)"

h=$(curl -sI --max-time 5 "$API_URL/pagina1/estilo.9f8e7d.css" | grep -i '^cache-control' | tr -d '\r')
[ -n "$h" ] && pass "asset .css: $h" || echo "  AVISO  el .css no lleva Cache-Control (cosmético)"

h=$(curl -sI --max-time 5 "$API_URL/pagina1/sub.txt" | grep -i '^cache-control' | tr -d '\r')
if [ -z "$h" ]; then
  pass "un archivo sin extensión NO lleva caché (se sirve como está, sin regla)"
else
  echo "  INFO  sub.txt lleva: $h"
fi

echo
echo "== 14. RAM de los dos contenedores =="
docker stats --no-stream --format '  {{.Name}}\t{{.MemUsage}}' lab-api lab-caddy 2>/dev/null

echo
echo "== 14b. sitios privados =="
TOK=$ADMIN
adm() { curl -s --max-time 10 -H "Authorization: Bearer $ADMIN" "$@"; }
codigo() { curl -s -o /dev/null -w '%{http_code}' --max-time 10 --path-as-is "$@"; }
TMPP=$(mktemp -d)
CLAVE=clave-de-laboratorio-123
SECRETO=CONTENIDO-RESERVADO
printf '%s\n' "$CLAVE" > "$TMPP/clave"
mkdir -p "$TMPP/s/sub" "$TMPP/s/.well-known"
for f in index.html sub/index.html secreto.js .well-known/a.txt; do echo "$SECRETO" > "$TMPP/s/$f"; done
(cd "$TMPP/s" && python3 -I -m zipfile -c ../s.zip index.html sub secreto.js .well-known)
adm -o /dev/null -d '{"slug":"privado","source_type":"upload"}' "$API_URL/api/v1/sites"
for i in 1 2; do adm -o /dev/null -F "file=@$TMPP/s.zip" "$API_URL/api/v1/sites/privado/upload"; done
[ "$(curl -s --max-time 5 "$API_URL/privado/secreto.js")" = "$SECRETO" ] \
  && pass "antes de la contraseña es público" || fail "preparación" "no se publicó el sitio privado"
cli privado privado --archivo "$TMPP/clave" >/dev/null \
  && pass "agentsites privado, y comprueba desde fuera que la pide" || fail "agentsites privado" "falló"

for ruta in /privado/ /privado/index.html /privado/secreto.js /privado/sub/ /privado/sub \
            /privado/.well-known/a.txt /privado/v/1/index.html /privado/noexiste; do
  code=$(codigo "$API_URL$ruta")
  [ "$code" = "401" ] && pass "sin contraseña $ruta = 401" || fail "sin contraseña $ruta" "status=$code"
done

# Intentos de llegar al contenido por una ruta que no parezca la del sitio.
fugas=""
for ruta in //privado/secreto.js ///privado//secreto.js /./privado/secreto.js /pagina1/../privado/secreto.js \
            /pagina1/%2e%2e/privado/secreto.js /pagina1/%2e%2e/%2e%2e/privado/current/secreto.js \
            /pagina1%2F..%2Fprivado/secreto.js /pagina1/..%2F..%2Fprivado/current/secreto.js \
            /pagina1/x/../../privado/secreto.js /privado%2Fsecreto.js /%70rivado/secreto.js \
            /PRIVADO/secreto.js /privado/secreto.js%0A /privado/x%0A/../secreto.js /x%0A/../privado/secreto.js \
            /pagina1/..%5Cprivado/secreto.js /privado/current/secreto.js '/pagina1/%3F/../../privado/secreto.js'; do
  cuerpo=$(curl -s -L --max-redirs 3 --max-time 5 --path-as-is "$API_URL$ruta")
  echo "$cuerpo" | grep -q "$SECRETO" && fugas="$fugas $ruta"
done
[ -z "$fugas" ] && pass "ninguna ruta torcida entrega contenido privado" || fail "FUGA" "$fugas"

ver() { curl -s -u "x:$CLAVE" --max-time 10 -H 'CF-Connecting-IP: 198.51.100.1' "$@"; }
[ "$(ver "$API_URL/privado/secreto.js")" = "$SECRETO" ] && pass "con contraseña se ve" || fail "con contraseña" "no entra"
for ruta in /privado/ /privado/secreto.js; do
  h=$(ver -D - -o /dev/null "$API_URL$ruta" | tr -d '\r')
  echo "$h" | grep -qi '^cache-control: private, no-store$' && echo "$h" | grep -qi '^x-robots-tag: noindex' \
    && [ "$(echo "$h" | grep -ci '^cache-control')" = "1" ] \
    && pass "$ruta privado: no-store y noindex" || fail "cabeceras $ruta" "$(echo "$h" | grep -i 'cache\|robots' | tr '\n' ' ')"
done
h=$(curl -sI --max-time 5 "$API_URL/privado/" | tr -d '\r')
echo "$h" | grep -qi '^x-robots-tag: noindex' \
  && pass "el 401 también lleva noindex" || fail "401" "sin X-Robots-Tag"
[ "$(echo "$h" | grep -ci '^cache-control')" = "1" ] && echo "$h" | grep -qi '^cache-control: private, no-store$' \
  && pass "el 401 lleva un solo Cache-Control" || fail "401 caché" "$(echo "$h" | grep -i '^cache' | tr '\n' ' ')"
curl -sI --max-time 5 "$API_URL/pagina1/index.html" | grep -qi 'x-robots-tag\|no-store' \
  && fail "sitio público" "heredó las cabeceras de privado" || pass "el sitio público no cambió"
[ "$(codigo "$API_URL/_acceso/privado")" = "404" ] && pass "/_acceso no se publica por Caddy" || fail "/_acceso" "accesible"

mala() { codigo -u x:mala-mala-mala -H 'CF-Connecting-IP: 203.0.113.50' "$API_URL/privado/"; }
for i in $(seq 1 10); do mala >/dev/null; done
[ "$(mala)" = "429" ] && pass "contraseñas malas: 429" || fail "límite de contraseñas" "sin 429"

docker stop -t 5 lab-api >/dev/null 2>&1
[ "$(codigo "$API_URL/pagina1/")" = "200" ] && pass "con la API caída, lo público sigue" || fail "API caída" "lo público cayó"
code=$(codigo -u "x:$CLAVE" "$API_URL/privado/secreto.js")
cuerpo=$(curl -s --max-time 10 -u "x:$CLAVE" "$API_URL/privado/secreto.js")
[ "$code" = "502" ] && ! echo "$cuerpo" | grep -q "$SECRETO" \
  && pass "con la API caída, lo privado da 502 (cerrado)" || fail "API caída" "privado dio $code"
docker start lab-api >/dev/null
for i in $(seq 1 30); do docker exec lab-api agentsites --check >/dev/null 2>&1 && break; sleep 1; done
cli publico privado >/dev/null && [ "$(codigo "$API_URL/privado/secreto.js")" = "200" ] \
  && pass "agentsites publico lo vuelve a abrir" || fail "publico" "sigue cerrado"
rm -rf "$TMPP" "$TMPH"

echo
echo "== 15. apagado limpio =="
docker stop -t 5 lab-api >/dev/null 2>&1
docker logs lab-api 2>&1 | grep -q "cerrando" && pass "SIGTERM → salida limpia (registró el cierre)" || fail "apagado" "no registró el cierre"

echo
echo "Resumen: $PASS PASS / $FAIL FALLA"
[ $FAIL -eq 0 ] || exit 1
