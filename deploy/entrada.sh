#!/bin/sh
# Punto de entrada de las dos imágenes. Como root, deja los volúmenes de VOLUMENES
# a nombre de 10001:10001 y luego sustituye el proceso por "$@" con ese usuario.
# Las instalaciones anteriores corrían como root: sin este paso, sus volúmenes
# quedarían ilegibles o de solo lectura para el servicio.
#
# La API y Caddy usan el mismo uid para que Caddy lea lo publicado. El volumen de
# sitios no está en la lista de Caddy: lo monta :ro y solo la API lo modifica.
set -eu

USUARIO=10001
GRUPO=10001

fallar() {
  echo "entrada: ERROR: $*" >&2
  exit 1
}

[ "$(id -u)" = 0 ] ||
  fallar "el contenedor debe arrancar como root (user \"0:0\"); este script le quita los privilegios"

for dir in $VOLUMENES; do
  # Solo lo que no sea ya del usuario. find no sigue enlaces simbólicos y chown -h
  # cambia el enlace, nunca su destino.
  find "$dir" \( ! -user "$USUARIO" -o ! -group "$GRUPO" \) -exec chown -h "$USUARIO:$GRUPO" {} + ||
    fallar "no se pudo dejar $dir a nombre de $USUARIO:$GRUPO (¿volumen de solo lectura o sin soporte de chown?)"
  # Modos heredados (un zip con archivos 0200, por ejemplo) que root podía saltarse.
  find "$dir" \( -type d ! -perm -700 -o -type f ! -perm -600 \) -exec chmod u+rwX {} + ||
    fallar "no se pudieron corregir los permisos dentro de $dir"
  # Comprobación real escribiendo: cubre montajes :ro y sistemas de archivos remotos.
  su-exec "$USUARIO:$GRUPO" sh -c 'f=$(mktemp "$1/.escritura.XXXXXX") && rm -f "$f"' sh "$dir" ||
    fallar "el volumen $dir no se puede escribir con el uid $USUARIO"
done

exec su-exec "$USUARIO:$GRUPO" "$@"
