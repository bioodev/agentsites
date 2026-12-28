# Imagen de AgentSites. Multi-stage hasta `scratch`: el binario es de CGO_ENABLED=0
# (el driver SQLite es Go puro), así que no necesita libc ni shell.
#
# git sí hace falta en runtime: el deploy clona repos de Gitea. Eso descarta
# scratch, y el Alpine final se queda en unos 12 MB con git incluido.

# ---------- build ----------
FROM golang:1.27.5-alpine AS build

# git solo hace falta para el go mod download si algún módulo lo exige.
RUN apk add --no-cache git ca-certificates

WORKDIR /src

# Primero go.mod/go.sum: mientras no cambien, la capa de módulos se cachea y una
# rebuild tras tocar solo código no vuelve a descargar nada.
COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG VERSION=dev
# CGO_ENABLED=0 es lo que permite la imagen sin libc. -trimpath quita rutas de
# compilación del binario; -s -w quitan la tabla de símbolos y el DWARF.
RUN CGO_ENABLED=0 go build \
      -trimpath \
      -ldflags="-s -w -X main.version=${VERSION}" \
      -o /out/agentsites ./cmd/agentsites

# Verificar que el binario arranca: un binario que no corre hasta el despliegue
# es un fallo que se descubre tarde.
RUN /out/agentsites --version

# ---------- runtime ----------
FROM alpine:3.25

# git: el deploy clona. ca-certificates: TLS contra Gitea y ACME. tzdata: las
# marcas de tiempo del log en RFC3339 con zona local. su-exec: bajar de root.
# git openssh-client NO se instala: el clon es por HTTPS con token, y meter ssh
# sería añadir una superficie de ataque que no se usa.
RUN apk add --no-cache git ca-certificates tzdata su-exec \
 && addgroup -S -g 10001 agentsites \
 && adduser  -S -u 10001 -G agentsites -H -s /sbin/nologin agentsites

COPY --from=build /out/agentsites /usr/local/bin/agentsites
COPY deploy/entrada.sh /usr/local/bin/entrada.sh

# Directorios de trabajo, ya a nombre del usuario del servicio para que los
# volúmenes nuevos nazcan así.
RUN mkdir -p /srv/sites /data /var/log/agentsites \
 && chown 10001:10001 /srv/sites /data /var/log/agentsites

# El contenedor arranca como root solo para que entrada.sh pueda cambiar el dueño
# de los volúmenes heredados; el proceso del servicio corre con el uid 10001.
USER 0:0

ENV VOLUMENES="/srv/sites /data /var/log/agentsites"

ENV AGENTSITES_ADDR=":8080" \
    AGENTSITES_SITES_DIR="/srv/sites" \
    AGENTSITES_DB="/data/agentsites.db" \
    AGENTSITES_BASE_URL="https://sites.example.com"

EXPOSE 8080

# El healthcheck lo hace el propio binario: la imagen no tiene curl, ni wget, ni
# shell. `agentsites --check` hace un GET a su propio /healthz y sale 0 o 1.
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
  CMD ["/usr/local/bin/agentsites", "--check"]

ENTRYPOINT ["/bin/sh", "/usr/local/bin/entrada.sh", "/usr/local/bin/agentsites"]
