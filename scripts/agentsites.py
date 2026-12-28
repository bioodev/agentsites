#!/usr/bin/env python3
"""Publica proyectos buildless en sites.example.com desde esta máquina.

    agentsites salud
    agentsites sitios
    agentsites publicar <slug> <carpeta|zip> [--subdir DIR] [--versiones N]
    agentsites gitea <slug> <url-repo> [--rama main] [--subdir dist]
    agentsites versiones <slug>
    agentsites rollback <slug> <version>
    agentsites borrar <slug> --si

Solo con el token de administrador:

    agentsites tokens
    agentsites token-crear <nombre> <archivo> [--dias N] [--sitios a,b]
    agentsites token-revocar <nombre>
    agentsites rotar-secreto <slug>
    agentsites privado <slug> [--archivo F]    (pide la contraseña, 12 a 72 bytes)
    agentsites publico <slug>

El token se lee de $AGENTSITES_API_TOKEN, de $AGENTSITES_TOKEN_FILE o de
~/.config/agentsites/token (modo 600) o, si no existe, del llavero (service
agentsites-admin). Nunca se imprime ni se pasa por argumentos.
"""
import datetime
import getpass
import http.client
import json
import mimetypes
import os
import shutil
import socket
import ssl
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request
import zipfile

BASE = os.environ.get("AGENTSITES_BASE", "https://sites.example.com").rstrip("/")
TOKEN_FILE = os.path.expanduser(
    os.environ.get("AGENTSITES_TOKEN_FILE", "~/.config/agentsites/token")
)
EXCLUIDOS = {
    ".git", "node_modules", ".venv", "venv", "__pycache__", ".idea", ".vscode",
    ".DS_Store", "Thumbs.db", ".sass-cache", ".parcel-cache", ".next", ".cache",
}


def token_del_llavero():
    """Lee la entrada `service agentsites-admin` del llavero, si hay secret-tool."""
    try:
        r = subprocess.run(["secret-tool", "lookup", "service", "agentsites-admin"],
                           capture_output=True, text=True, timeout=30)
    except (OSError, subprocess.SubprocessError):
        return ""
    return r.stdout.strip() if r.returncode == 0 else ""


AVISADO = False


def avisar_llavero():
    """Deja constancia, una vez, de que se usa el token del llavero. En una
    terminal es lo normal para la persona dueña y no se avisa; sin terminal (un
    agente o un script) conviene que se note que actúa como administrador."""
    global AVISADO
    if AVISADO or sys.stderr.isatty():
        return
    AVISADO = True
    print("aviso: uso el token de administrador del llavero (agentsites-admin)",
          file=sys.stderr)


def token():
    t = os.environ.get("AGENTSITES_API_TOKEN")
    if t:
        return t
    if not os.path.exists(TOKEN_FILE):
        # Quien indica un archivo quiere ese token: caer al del llavero, que es el
        # de administrador, convertiría una ruta mal escrita en más permisos.
        if "AGENTSITES_TOKEN_FILE" in os.environ:
            sys.exit(f"AGENTSITES_TOKEN_FILE apunta a {TOKEN_FILE!r}, que no existe")
        t = token_del_llavero()
        if t:
            avisar_llavero()
            return t
        sys.exit(f"no hay token: ni {TOKEN_FILE} ni el llavero (service agentsites-admin)")
    try:
        t = open(TOKEN_FILE).read().strip()
    except OSError as e:
        sys.exit(f"no puedo leer el token en {TOKEN_FILE}: {e}")
    if not t:
        sys.exit(f"el token en {TOKEN_FILE} está vacío")
    modo = os.stat(TOKEN_FILE).st_mode & 0o777
    if modo & 0o077:
        print(f"aviso: {TOKEN_FILE} tiene permisos {modo:o}; debería ser 600",
              file=sys.stderr)
    return t


def base_segura():
    """AGENTSITES_BASE debe ser https; http solo hacia el propio equipo."""
    partes = urllib.parse.urlsplit(BASE)
    local = partes.hostname in ("localhost", "127.0.0.1", "::1")
    if partes.scheme != "https" and not (partes.scheme == "http" and local):
        sys.exit("AGENTSITES_BASE debe ser https (http solo para localhost)")
    return partes


def api(metodo, ruta, cuerpo=None, timeout=120):
    base_segura()
    url = BASE + ruta
    datos = json.dumps(cuerpo).encode() if cuerpo is not None else None
    req = urllib.request.Request(url, method=metodo, data=datos)
    req.add_header("Authorization", "Bearer " + token())
    req.add_header("User-Agent", "agentsites-cli-local/1.0")
    if datos is not None:
        req.add_header("Content-Type", "application/json")
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            crudo = r.read()
            return r.status, (json.loads(crudo) if crudo else {})
    except urllib.error.HTTPError as e:
        crudo = e.read()
        try:
            return e.code, json.loads(crudo)
        except Exception:
            return e.code, {"raw": crudo.decode(errors="replace")[:300]}


def fallo(st, cuerpo, contexto):
    msg = ""
    if isinstance(cuerpo, dict):
        err = cuerpo.get("error") or {}
        msg = f"{err.get('code', '')}: {err.get('message', '')}".strip(": ")
        msg = msg or json.dumps(cuerpo, ensure_ascii=False)[:300]
    sys.exit(f"{contexto}: HTTP {st} {msg}")


def raiz_del_sitio(ruta, subdir):
    """Devuelve la carpeta cuyos CONTENIDOS se publican (index.html en la raíz)."""
    if os.path.isfile(ruta):
        return ruta
    if not os.path.isdir(ruta):
        sys.exit(f"no existe: {ruta}")
    candidatos = [os.path.join(ruta, subdir)] if subdir else [
        ruta, os.path.join(ruta, "dist"), os.path.join(ruta, "build"),
        os.path.join(ruta, "public"), os.path.join(ruta, "out"),
    ]
    for c in candidatos:
        if os.path.isfile(os.path.join(c, "index.html")):
            return c
    sys.exit(
        f"no encuentro index.html en {ruta}"
        + (f"/{subdir}" if subdir else " (ni en dist/, build/, public/, out/)")
        + "\nusa --subdir DIR para indicar la carpeta que se publica"
    )


def es_oculto(nombre):
    """Igual que esOculto en internal/deploy/versions.go: .env, .git y similares,
    salvo .well-known, que es la excepción estándar."""
    return nombre.startswith(".") and nombre != ".well-known"


def limpiar_zip(ruta):
    """Si el zip trae entradas ocultas, escribe una copia sin ellas y devuelve
    (ruta_de_la_copia, cuántas_omitió). Si no, devuelve (ruta, 0). Nunca toca el
    original."""
    with zipfile.ZipFile(ruta) as origen:
        ocultas = [i for i in origen.infolist()
                   if any(es_oculto(seg) for seg in i.filename.split("/"))]
        if not ocultas:
            return ruta, 0
        ocultos = {i.filename for i in ocultas}
        fd, destino = tempfile.mkstemp(prefix="agentsites-", suffix=".zip")
        os.close(fd)
        try:
            with zipfile.ZipFile(destino, "w", zipfile.ZIP_DEFLATED) as z:
                for info in origen.infolist():
                    if info.filename in ocultos:
                        continue
                    with origen.open(info) as src, z.open(info.filename, "w") as dst:
                        shutil.copyfileobj(src, dst)
        except BaseException:
            os.unlink(destino)
            raise
    return destino, len(ocultos)


def empaquetar(carpeta):
    """Zipa el CONTENIDO de la carpeta: index.html queda en la raíz del zip.
    Omite los archivos y carpetas ocultos (.env, .npmrc, .git…)."""
    fd, destino = tempfile.mkstemp(prefix="agentsites-", suffix=".zip")
    os.close(fd)
    n = 0
    with zipfile.ZipFile(destino, "w", zipfile.ZIP_DEFLATED) as z:
        for base, dirs, ficheros in os.walk(carpeta):
            dirs[:] = sorted(d for d in dirs if d not in EXCLUIDOS and not es_oculto(d))
            for f in sorted(ficheros):
                if f in EXCLUIDOS or es_oculto(f):
                    continue
                completo = os.path.join(base, f)
                if os.path.islink(completo):
                    print(f"aviso: omito el symlink {completo}", file=sys.stderr)
                    continue
                rel = os.path.relpath(completo, carpeta)
                z.write(completo, rel)
                n += 1
    return destino, n


def revisar_rutas_absolutas(carpeta):
    """Avisa de src="/x" o href="/x": bajo /<slug>/ eso da 404 (regla de la guía)."""
    avisos = []
    for f in ("index.html",):
        p = os.path.join(carpeta, f)
        if not os.path.isfile(p):
            continue
        try:
            html = open(p, encoding="utf-8", errors="replace").read()
        except OSError:
            continue
        for marca in ('src="/', "src='/", 'href="/', "href='/", 'url(/', "url('/"):
            if marca in html.replace('href="//', "").replace("href='//", ""):
                avisos.append(f"{f} usa rutas absolutas (empiezan por /)")
                break
    for a in dict.fromkeys(avisos):
        print(f"aviso: {a}; bajo /<slug>/ darán 404. Usa ./recurso", file=sys.stderr)


def guardar_secreto(slug, cuerpo):
    """El secreto del webhook se devuelve UNA sola vez al crear: se guarda ya."""
    secreto = (cuerpo.get("webhook") or {}).get("secret")
    if not secreto:
        return
    carpeta = os.path.expanduser("~/.config/agentsites/webhooks")
    os.makedirs(carpeta, mode=0o700, exist_ok=True)
    ruta = os.path.join(carpeta, f"{slug}.secret")
    fd = os.open(ruta, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w") as f:
        f.write(secreto + "\n")
    print(f"secreto del webhook en {ruta} (600; no se vuelve a mostrar)")


def asegurar_sitio(slug, subdir, fuente, versiones=None):
    st, cuerpo = api("GET", f"/api/v1/sites/{slug}")
    if st == 200:
        sitio = cuerpo.get("site", {})
        if sitio.get("source_type") != fuente:
            print(f"aviso: {slug} ya existe con source_type={sitio.get('source_type')};"
                  f" se publica igual", file=sys.stderr)
        return sitio
    if st != 404:
        fallo(st, cuerpo, f"consultar {slug}")
    payload = {"slug": slug, "source_type": fuente, "subdir": subdir}
    if versiones:
        payload["max_versions"] = versiones
    st, cuerpo = api("POST", "/api/v1/sites", payload)
    if st not in (200, 201):
        fallo(st, cuerpo, f"crear {slug}")
    print(f"creado el sitio {slug}")
    guardar_secreto(slug, cuerpo)
    return cuerpo.get("site", {})


def subir_zip(slug, zip_local):
    """POST multipart en streaming con http.client (no carga el zip en memoria)."""
    partes = base_segura()
    boundary = "----agentsites" + os.urandom(8).hex()
    cabecera = (
        f"--{boundary}\r\n"
        f'Content-Disposition: form-data; name="file"; filename="{os.path.basename(zip_local)}"\r\n'
        "Content-Type: application/zip\r\n\r\n"
    ).encode()
    pie = f"\r\n--{boundary}--\r\n".encode()
    tam = os.path.getsize(zip_local) + len(cabecera) + len(pie)
    if partes.scheme == "http":  # solo el propio equipo, ver base_segura
        conn = http.client.HTTPConnection(partes.hostname, partes.port or 80, timeout=600)
    else:
        conn = http.client.HTTPSConnection(partes.hostname, partes.port or 443,
                                           timeout=600, context=ssl.create_default_context())
    try:
        conn.putrequest("POST", f"/api/v1/sites/{slug}/upload")
        conn.putheader("Authorization", "Bearer " + token())
        conn.putheader("User-Agent", "agentsites-cli-local/1.0")
        conn.putheader("Content-Type", f"multipart/form-data; boundary={boundary}")
        conn.putheader("Content-Length", str(tam))
        conn.endheaders()
        conn.send(cabecera)
        with open(zip_local, "rb") as f:
            while True:
                trozo = f.read(1 << 20)
                if not trozo:
                    break
                conn.send(trozo)
        conn.send(pie)
        r = conn.getresponse()
        crudo = r.read()
        try:
            cuerpo = json.loads(crudo) if crudo else {}
        except Exception:
            cuerpo = {"raw": crudo.decode(errors="replace")[:300]}
        return r.status, cuerpo
    finally:
        conn.close()


def verificar(slug):
    url = f"{BASE}/{slug}/"
    req = urllib.request.Request(url)
    req.add_header("User-Agent", "agentsites-cli-local/1.0")
    try:
        with urllib.request.urlopen(req, timeout=60) as r:
            n = len(r.read())
            if r.status == 200 and n > 0:
                print(f"ok  {url}  ({n} bytes)")
                return True
            print(f"mal {url}  HTTP {r.status}, {n} bytes", file=sys.stderr)
    except urllib.error.HTTPError as e:
        if pide_clave(e):
            print(f"ok  {url}  (privado: pide contraseña)")
            return True
        print(f"mal {url}  HTTP {e.code}", file=sys.stderr)
    except (urllib.error.URLError, socket.timeout) as e:
        print(f"mal {url}  {e}", file=sys.stderr)
    return False


def pide_clave(error):
    """Dice si la respuesta es la de un sitio privado pidiendo contraseña."""
    return error.code == 401 and str(error.headers.get("WWW-Authenticate", "")).startswith("Basic")


def cmd_salud(_):
    st, cuerpo = api("GET", "/healthz", timeout=20)
    print(f"HTTP {st} {json.dumps(cuerpo, ensure_ascii=False)}")
    return 0 if st == 200 else 1


def cmd_sitios(_):
    st, cuerpo = api("GET", "/api/v1/sites")
    if st != 200:
        fallo(st, cuerpo, "listar sitios")
    sitios = cuerpo.get("sites", [])
    if not sitios:
        print("no hay sitios")
        return 0
    print(f"{'slug':28} {'ver':>3}  {'fuente':7}  url")
    for s in sorted(sitios, key=lambda x: x.get("slug", "")):
        print(f"{s.get('slug',''):28} {str(s.get('current_version') or '-'):>3}  "
              f"{(s.get('source_type') or '-'):7}  {s.get('url','')}"
              f"{'  (privado)' if s.get('private') else ''}")
    return 0


def cmd_publicar(argv):
    if len(argv) < 2:
        sys.exit("uso: agentsites publicar <slug> <carpeta|zip> [--subdir DIR] [--versiones N]")
    slug, ruta = argv[0], argv[1]
    subdir = None
    versiones = None
    i = 2
    while i < len(argv):
        if argv[i] == "--subdir" and i + 1 < len(argv):
            subdir = argv[i + 1]; i += 2
        elif argv[i] in ("--versiones", "--max-versiones") and i + 1 < len(argv):
            versiones = int(argv[i + 1]); i += 2
        else:
            sys.exit(f"opción desconocida: {argv[i]}")
    raiz = raiz_del_sitio(ruta, subdir)
    asegurar_sitio(slug, ".", "upload", versiones)
    if os.path.isfile(raiz):
        with zipfile.ZipFile(raiz) as z:
            if "index.html" not in z.namelist():
                sys.exit("el zip no tiene index.html en la raíz")
        zip_local, omitidos = limpiar_zip(raiz)
        # Solo se borra lo que se creó aquí: nunca el zip del usuario.
        temporal = zip_local != raiz
        if omitidos:
            print(f"aviso: omito {omitidos} entradas ocultas del zip", file=sys.stderr)
    else:
        revisar_rutas_absolutas(raiz)
        zip_local, n = empaquetar(raiz)
        temporal = True
        print(f"empaquetado {n} ficheros desde {raiz}")
    try:
        kb = os.path.getsize(zip_local) / 1024
        st, cuerpo = subir_zip(slug, zip_local)
        if st not in (200, 201):
            fallo(st, cuerpo, "subir el zip")
        print(f"publicado v{cuerpo.get('version')}  {cuerpo.get('size_bytes', 0)} bytes  "
              f"{cuerpo.get('file_count', '?')} ficheros  (zip {kb:.0f} KB)")
        if cuerpo.get("omitted"):
            omitidos_api = cuerpo["omitted"]
            lista = ", ".join(omitidos_api[:20])
            if len(omitidos_api) > 20:
                lista += f" y {len(omitidos_api) - 20} más"
            print(f"aviso: el servidor no publicó {len(omitidos_api)}: {lista}", file=sys.stderr)
        for aviso in cuerpo.get("warnings") or []:
            print(f"aviso: {aviso}; revisa antes de dejarlo publicado", file=sys.stderr)
    finally:
        if temporal:
            os.unlink(zip_local)
    return 0 if verificar(slug) else 1


def cmd_gitea(argv):
    if len(argv) < 2:
        sys.exit("uso: agentsites gitea <slug> <url-repo> [--rama main] [--subdir dist]")
    slug, repo = argv[0], argv[1]
    rama, subdir, versiones = "main", "dist", None
    i = 2
    while i < len(argv):
        if argv[i] == "--rama" and i + 1 < len(argv):
            rama = argv[i + 1]; i += 2
        elif argv[i] == "--subdir" and i + 1 < len(argv):
            subdir = argv[i + 1]; i += 2
        elif argv[i] in ("--versiones", "--max-versiones") and i + 1 < len(argv):
            versiones = int(argv[i + 1]); i += 2
        else:
            sys.exit(f"opción desconocida: {argv[i]}")
    st, cuerpo = api("GET", f"/api/v1/sites/{slug}")
    if st == 404:
        payload = {"slug": slug, "source_type": "gitea", "source_url": repo,
                   "branch": rama, "subdir": subdir}
        if versiones:
            payload["max_versions"] = versiones
        st, cuerpo = api("POST", "/api/v1/sites", payload)
        if st not in (200, 201):
            fallo(st, cuerpo, f"crear {slug}")
        print(f"creado el sitio {slug} desde Gitea")
        guardar_secreto(slug, cuerpo)
    elif st != 200:
        fallo(st, cuerpo, f"consultar {slug}")
    st, cuerpo = api("POST", f"/api/v1/sites/{slug}/deploy")
    if st not in (200, 202):
        fallo(st, cuerpo, "lanzar el deploy")
    dep = cuerpo.get("deployment_id") or cuerpo.get("id")
    print(f"deploy {dep} lanzado; esperando…")
    for _ in range(60):
        st, d = api("GET", f"/api/v1/deployments/{dep}")
        info = d.get("deployment", d)
        estado = info.get("status")
        if estado in ("success", "failed", "cancelled"):
            print(f"deploy {dep}: {estado}  version={info.get('version')}  "
                  f"{(info.get('duration_ms') or 0)}ms  error={info.get('error') or '-'}")
            return 0 if estado == "success" and verificar(slug) else 1
        time.sleep(2)
    print("el deploy sigue corriendo tras 120s; revisa con 'agentsites versiones "
          f"{slug}'", file=sys.stderr)
    return 1


def cmd_versiones(argv):
    if not argv:
        sys.exit("uso: agentsites versiones <slug>")
    slug = argv[0]
    st, cuerpo = api("GET", f"/api/v1/sites/{slug}/versions")
    if st != 200:
        fallo(st, cuerpo, f"versiones de {slug}")
    for v in cuerpo.get("versions", []):
        print(json.dumps(v, ensure_ascii=False))
    st, cuerpo = api("GET", f"/api/v1/sites/{slug}/deployments")
    if st == 200:
        print("--- deploys ---")
        for d in cuerpo.get("deployments", [])[:10]:
            print(f"{d.get('id')}  {d.get('status')}  v{d.get('version')}  "
                  f"{d.get('trigger', '')}  {d.get('actor') or '-'}  {d.get('started_at', '')}")
    return 0


def cmd_rollback(argv):
    if len(argv) < 2:
        sys.exit("uso: agentsites rollback <slug> <version>")
    st, cuerpo = api("POST", f"/api/v1/sites/{argv[0]}/rollback",
                     {"version": int(argv[1])})
    if st not in (200, 201, 202):
        fallo(st, cuerpo, "rollback")
    print(json.dumps(cuerpo, ensure_ascii=False)[:300])
    return 0 if verificar(argv[0]) else 1


def cmd_borrar(argv):
    if not argv or "--si" not in argv:
        sys.exit("uso: agentsites borrar <slug> --si   (borra el sitio y sus versiones)")
    slug = [a for a in argv if not a.startswith("--")][0]
    st, cuerpo = api("DELETE", f"/api/v1/sites/{slug}")
    if st not in (200, 202, 204):
        fallo(st, cuerpo, f"borrar {slug}")
    print(f"borrado {slug}")
    return 0


def cmd_tokens(_):
    st, cuerpo = api("GET", "/api/v1/tokens")
    if st != 200:
        fallo(st, cuerpo, "listar tokens")
    for t in cuerpo.get("tokens", []):
        estado = f"revocado {t['revoked_at']}" if t.get("revoked_at") else "activo"
        if t.get("expires_at") and not t.get("revoked_at"):
            estado = f"caduca {t['expires_at']}"
            if fecha(t["expires_at"]) <= datetime.datetime.now(datetime.timezone.utc):
                estado = f"caducado {t['expires_at']}"
        sitios = ",".join(t.get("sites") or []) or "todos"
        print(f"{t['name']:28} {t['created_at']}  {estado}  sitios: {sitios}")
    return 0


def fecha(texto):
    return datetime.datetime.fromisoformat(texto.replace("Z", "+00:00"))


def opciones_token(argv):
    """Lee --dias y --sitios. Cualquier otra cosa es un error: una opción mal
    escrita no puede terminar en un token sin límites."""
    uso = "uso: agentsites token-crear <nombre> <archivo> [--dias N] [--sitios a,b]"
    if len(argv) < 2 or len(argv) % 2:
        sys.exit(uso)
    pedido = {"name": argv[0]}
    for opcion, valor in zip(argv[2::2], argv[3::2]):
        if opcion == "--dias" and valor.isdigit() and int(valor) > 0:
            caduca = datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(days=int(valor))
            pedido["expires_at"] = caduca.strftime("%Y-%m-%dT%H:%M:%SZ")
        elif opcion == "--sitios" and (sitios := [x.strip() for x in valor.split(",") if x.strip()]):
            pedido["sites"] = sitios
        else:
            sys.exit(uso)
    return pedido


def cmd_token_crear(argv):
    pedido = opciones_token(argv)
    nombre, ruta = argv[0], os.path.expanduser(argv[1])
    # El archivo se crea antes de pedir el token: si no se puede, no queda un
    # token activo que nadie conserva.
    try:
        fd = os.open(ruta, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    except OSError as e:
        sys.exit(f"no puedo crear {ruta}: {e}")
    creado = False
    try:
        st, cuerpo = api("POST", "/api/v1/tokens", pedido)
        if st != 201:
            fallo(st, cuerpo, f"crear el token {nombre}")
        os.write(fd, (cuerpo["token"] + "\n").encode())
        creado = True
    finally:
        os.close(fd)
        if not creado:
            os.unlink(ruta)
    print(f"token de {nombre} en {ruta} (600; no se vuelve a mostrar)")
    return 0


def cmd_token_revocar(argv):
    if len(argv) != 1:
        sys.exit("uso: agentsites token-revocar <nombre>")
    nombre = urllib.parse.quote(argv[0], safe="")
    st, cuerpo = api("DELETE", f"/api/v1/tokens/{nombre}")
    if st != 204:
        fallo(st, cuerpo, f"revocar {argv[0]}")
    print(f"token de {argv[0]} revocado")
    return 0


def cmd_rotar_secreto(argv):
    if len(argv) != 1:
        sys.exit("uso: agentsites rotar-secreto <slug>")
    slug = argv[0]
    st, cuerpo = api("POST", f"/api/v1/sites/{urllib.parse.quote(slug, safe='')}/webhook-secret")
    if st != 200:
        fallo(st, cuerpo, f"rotar el secreto de {slug}")
    guardar_secreto(slug, cuerpo)
    print("cópialo en el webhook de Gitea: el anterior ya no sirve")
    return 0


def leer_clave(argv):
    """La contraseña sale de un archivo o del teclado, nunca de los argumentos."""
    if len(argv) == 3 and argv[1] == "--archivo":
        try:
            with open(os.path.expanduser(argv[2]), encoding="utf-8") as f:
                return f.readline().rstrip("\r\n")
        except OSError as e:
            sys.exit(f"no puedo leer la contraseña: {e}")
    if len(argv) != 1:
        sys.exit("uso: agentsites privado <slug> [--archivo F]")
    clave = getpass.getpass("contraseña del sitio: ")
    if clave != getpass.getpass("repítela: "):
        sys.exit("las contraseñas no coinciden")
    return clave


def esta_protegido(slug):
    """Pide el sitio sin credenciales, como un visitante cualquiera."""
    req = urllib.request.Request(f"{BASE}/{slug}/")
    req.add_header("User-Agent", "agentsites-cli-local/1.0")
    try:
        with urllib.request.urlopen(req, timeout=60):
            return False
    except urllib.error.HTTPError as e:
        return pide_clave(e)
    except (urllib.error.URLError, socket.timeout):
        return False


def cmd_privado(argv):
    if not argv:
        sys.exit("uso: agentsites privado <slug> [--archivo F]")
    slug = argv[0]
    clave = leer_clave(argv)
    st, cuerpo = api("PUT", f"/api/v1/sites/{urllib.parse.quote(slug, safe='')}/password",
                     {"password": clave})
    if st != 204:
        fallo(st, cuerpo, f"proteger {slug}")
    # La API puede haber guardado la contraseña y que el Caddy desplegado sea
    # anterior y no la exija: se comprueba desde fuera.
    if not esta_protegido(slug):
        print(f"ERROR: la contraseña se guardó pero {BASE}/{slug}/ NO la pide. "
              "Trátalo como público y revisa que Caddy esté actualizado.", file=sys.stderr)
        return 1
    print(f"{slug} ahora pide contraseña (cualquier usuario sirve).")
    print("Si antes era público, purga la caché de Cloudflare para sus URL.")
    return 0


def cmd_publico(argv):
    if len(argv) != 1:
        sys.exit("uso: agentsites publico <slug>")
    st, cuerpo = api("DELETE", f"/api/v1/sites/{urllib.parse.quote(argv[0], safe='')}/password")
    if st != 204:
        fallo(st, cuerpo, f"abrir {argv[0]}")
    print(f"{argv[0]} ya no pide contraseña")
    return 0


COMANDOS = {
    "salud": cmd_salud,
    "sitios": cmd_sitios,
    "publicar": cmd_publicar,
    "gitea": cmd_gitea,
    "versiones": cmd_versiones,
    "rollback": cmd_rollback,
    "borrar": cmd_borrar,
    "tokens": cmd_tokens,
    "token-crear": cmd_token_crear,
    "token-revocar": cmd_token_revocar,
    "rotar-secreto": cmd_rotar_secreto,
    "privado": cmd_privado,
    "publico": cmd_publico,
}

if __name__ == "__main__":
    if len(sys.argv) < 2 or sys.argv[1] in ("-h", "--help", "ayuda"):
        print(__doc__.strip())
        sys.exit(0 if len(sys.argv) > 1 else 2)
    cmd = COMANDOS.get(sys.argv[1])
    if not cmd:
        sys.exit(f"comando desconocido: {sys.argv[1]}\n\n{__doc__.strip()}")
    try:
        sys.exit(cmd(sys.argv[2:]))
    except KeyboardInterrupt:
        sys.exit(130)
