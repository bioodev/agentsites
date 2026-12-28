#!/usr/bin/env bash
# Prueba el docker-compose.yml de la raíz: https con dominio y confianza en la IP
# que informa Cloudflare. Usa su propio proyecto y lo borra al terminar.
#
#   ./scripts/probar-ejemplo.sh
set -uo pipefail
cd "$(dirname "$0")/.."

export COMPOSE_PROJECT_NAME=agentsites-prueba-ejemplo
export AGENTSITES_API_TOKEN=0123456789abcdef0123456789abcdef
export AGENTSITES_PUERTO=127.0.0.1:18090 AGENTSITES_PUERTO_TLS=127.0.0.1:18453
PASS=0; FAIL=0
pass() { printf '  PASS  %s\n' "$1"; PASS=$((PASS+1)); }
fail() { printf '  FALLA %s (%s)\n' "$1" "$2"; FAIL=$((FAIL+1)); }
limpiar() { docker compose down -v >/dev/null 2>&1; }
trap limpiar EXIT

levantar() { limpiar; docker compose up -d --build >/dev/null 2>&1; sleep 12; }
# Once claves malas, cada una diciendo venir de una IP distinta.
once_fallos() {
  for i in $(seq 1 11); do
    curl -s -o /dev/null -w '%{http_code}\n' --max-time 5 -H "CF-Connecting-IP: 203.0.113.$i" \
      -H 'Authorization: Bearer mala' http://127.0.0.1:18090/api/v1/sites
  done | tail -1
}

levantar
c=$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 http://127.0.0.1:18090/healthz)
[ "$c" = 200 ] && pass "sin dominio: http responde" || fail "http" "$c"
c=$(once_fallos)
[ "$c" = 429 ] && pass "una IP inventada no esquiva el límite" || fail "IP inventada" "$c"

export AGENTSITES_TRAS_CLOUDFLARE=si
levantar
c=$(once_fallos)
[ "$c" = 401 ] && pass "tras Cloudflare: se usa la IP que informa" || fail "IP de Cloudflare" "$c"
unset AGENTSITES_TRAS_CLOUDFLARE

export AGENTSITES_DOMINIO=localhost
levantar
c=$(curl -sk -o /dev/null -w '%{http_code}' --max-time 10 --resolve localhost:18453:127.0.0.1 https://localhost:18453/healthz)
[ "$c" = 200 ] && pass "con dominio: https responde" || fail "https" "$c"
c=$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 -H 'Host: localhost' http://127.0.0.1:18090/healthz)
[ "$c" = 308 ] && pass "con dominio: http redirige a https" || fail "redirección" "$c"

echo "Resumen: $PASS PASS / $FAIL FALLA"
[ "$FAIL" -eq 0 ]
