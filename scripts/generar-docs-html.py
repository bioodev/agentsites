#!/usr/bin/env python3
"""Genera la documentación de la API en HTML plano desde el openapi.yaml.

Por qué generarla y no mantenerla a mano:

  · Una tabla escrita a mano queda vieja en cuanto el contrato cambia, y nadie se
    da cuenta: el sitio sigue publicado y el endpoint nuevo no aparece. Al
    generarla desde el propio spec, no puede desincronizarse.
  · Una UI como swagger-ui necesita ejecutar JavaScript. Si el requisito es "una
    página para pasear el JSON", HTML estático es la respuesta correcta, no un
    parche: no hay nada que pueda fallar en el cliente.

Qué genera:

  · Índice de operaciones agrupado por tag, con método y ruta
  · Descripción, parámetros, cuerpos y respuestas de cada operación
  · Un ejemplo de curl por operación, con el token como variable de entorno
  · Los esquemas, con sus campos y cuáles son obligatorios

Uso:

    python3 scripts/generar-docs-html.py

Escribe internal/httpapi/static/docs.html, que el servidor sirve en /docs
sustituyendo los marcadores {{VERSION}} y {{CONTENIDO}}.
"""

import html
import json
import re
import sys
from pathlib import Path

RAIZ = Path(__file__).resolve().parent.parent
SPEC = RAIZ / "internal" / "httpapi" / "openapi.yaml"
PLANTILLA = RAIZ / "internal" / "httpapi" / "static" / "index.html"
SALIDA = RAIZ / "internal" / "httpapi" / "static" / "docs.html"

# El orden de los métodos en la tabla: los de lectura primero, porque son los que
# se miran. El orden de un set es aleatorio en Python, y una página que cambia en
# cada regeneración produce ruido en el diff.
ORDEN_METODOS = ["get", "post", "put", "patch", "delete"]

PLANTILLA_VACIA = '<p class="aviso">Documentación no disponible.</p>'


def esc(s) -> str:
    """Escapa para HTML. Sin esto, una descripción con < o & rompe la pagina."""
    if s is None:
        return ""
    return html.escape(str(s), quote=True)


def cargar_spec() -> dict:
    """Carga el YAML del contrato.

    PyYAML es una dependencia dura a proposito: el generador es una herramienta de
    desarrollo, no parte del servicio. El binario en Go no lo necesita. Si
    faltara, se dice claro en vez de inventar un parser que(load) mal y produce
    una pagina incompleta sin avisar.
    """
    try:
        import yaml
    except ImportError:
        print(
            "falta PyYAML. Instálalo con:  python3 -m pip install pyyaml",
            file=sys.stderr,
        )
        raise SystemExit(2)
    return yaml.safe_load(SPEC.read_text(encoding="utf-8"))


def texto_schema(sch, resolver, nivel: int = 0) -> str:
    """Nombre legible de un schema: resuelve $ref y describe los inline."""
    if sch is None or nivel > 5:
        return "object"
    if "$ref" in sch:
        nombre = sch["$ref"].rsplit("/", 1)[-1]
        real = resolver(nombre)
        if real is None:
            return nombre
        if "enum" in real:
            return " | ".join(str(x) for x in real["enum"])
        if real.get("type") == "array":
            return "array[" + texto_schema(real.get("items"), resolver, nivel + 1) + "]"
        if real.get("type") == "object" or "properties" in real:
            return "object"
        return real.get("type") or "object"
    if "enum" in sch:
        return " | ".join(str(x) for x in sch["enum"])
    if sch.get("type") == "array":
        return "array[" + texto_schema(sch.get("items"), resolver, nivel + 1) + "]"
    if sch.get("type") == "object" or "properties" in sch:
        return "object"
    return sch.get("type") or "object"


def curl_ejemplo(metodo: str, ruta: str, op: dict, requiere_auth: bool) -> str:
    """Un curl invocable, con el token en una variable de entorno.

    El token va en $AGENTSITES_API_TOKEN y no en la linea: pegado en un terminal
    acaba en el historial y en el scrollback.
    """
    partes = ["curl", "-sS", "-X", metodo.upper()]
    if requiere_auth:
        partes.append('-H "Authorization: Bearer $AGENTSITES_API_TOKEN"')
    rb = op.get("requestBody")
    if rb:
        partes.append('-H "Content-Type: application/json"')
        ejemplo = None
        for media, defi in (rb.get("content") or {}).items():
            if "json" not in media:
                continue
            defi = defi or {}
            ejemplo = defi.get("example") or (defi.get("schema") or {}).get("example")
            if ejemplo is None and (defi.get("schema") or {}).get("$ref"):
                break
            break
        if isinstance(ejemplo, (dict, list)):
            partes.append("-d '" + json.dumps(ejemplo, ensure_ascii=False) + "'")
    partes.append(f'"{ruta}"')
    return " ".join(partes)


def params_de(op: dict, resolver) -> list:
    """Los parameters de una operacion, resolviendo $ref si aparecen."""
    ps = op.get("parameters")
    if not isinstance(ps, list):
        return []
    salida = []
    for p in ps:
        if not isinstance(p, dict):
            continue
        if "$ref" in p:
            p = resolver(p["$ref"].rsplit("/", 1)[-1]) or {}
        salida.append(p)
    return salida


def generar(spec: dict) -> str:
    tags = [t for t in (spec.get("tags") or []) if isinstance(t, dict)]
    nombre_por_tag = {t["name"]: t.get("description", "") for t in tags}
    orden_tags = [t["name"] for t in tags]
    componentes = spec.get("components") or {}
    esquemas = componentes.get("schemas") or {}
    respuestas = componentes.get("responses") or {}
    parametros = componentes.get("parameters") or {}

    def resolver_esquema(nombre):
        return esquemas.get(nombre)

    def resolver_param(nombre):
        return parametros.get(nombre)

    # Global security: si el spec declara una, todas las operaciones la piden salvo
    # que la sobreescriban con security: [].
    seguridad_global = bool(spec.get("security"))

    por_tag: dict = {}
    for ruta, item in (spec.get("paths") or {}).items():
        if not isinstance(item, dict):
            continue
        comun = item.get("parameters")
        for metodo in ORDEN_METODOS:
            if metodo not in item:
                continue
            op = dict(item[metodo] or {})
            if comun and "parameters" not in op:
                op["parameters"] = comun
            tag = (op.get("tags") or ["otros"])[0]
            por_tag.setdefault(tag, []).append((metodo, ruta, op))

    partes: list = ['<h2>Operaciones</h2>']
    if not por_tag:
        partes.append('<p class="aviso">El contrato no declara operaciones.</p>')

    todos = orden_tags + sorted(t for t in por_tag if t not in orden_tags)
    for tag in todos:
        ops = por_tag.get(tag)
        if not ops:
            continue
        partes.append('<section class="grupo">')
        partes.append(f"<h3>{esc(tag)}</h3>")
        if nombre_por_tag.get(tag):
            partes.append(f'<p class="sub">{esc(nombre_por_tag[tag])}</p>')
        partes.append(
            '<table class="ops"><thead><tr><th>Método</th><th>Ruta</th>'
            "<th>Qué hace</th></tr></thead><tbody>"
        )
        for metodo, ruta, op in ops:
            resumen = op.get("summary") or op.get("description") or ""
            partes.append(
                f'<tr><td><span class="m m-{metodo}">{metodo.upper()}</span></td>'
                f"<td><code>{esc(ruta)}</code></td><td>{esc(resumen)}</td></tr>"
            )
        partes.append("</tbody></table>")

        for metodo, ruta, op in ops:
            partes.append(
                f'<details class="op"><summary><span class="m m-{metodo}">'
                f"{metodo.upper()}</span> <code>{esc(ruta)}</code></summary>"
            )
            if op.get("description"):
                partes.append(f"<p>{esc(op['description'])}</p>")
            if op.get("operationId"):
                partes.append(
                    f'<p class="sub">operationId: <code>{esc(op["operationId"])}</code></p>'
                )

            ps = params_de(op, resolver_param)
            if ps:
                partes.append(
                    '<h4>Parámetros</h4><table class="campos"><thead><tr>'
                    "<th>Nombre</th><th>En</th><th>Tipo</th><th>Obligatorio</th>"
                    "<th>Qué es</th></tr></thead><tbody>"
                )
                for p in ps:
                    partes.append(
                        f'<tr><td><code>{esc(p.get("name"))}</code></td>'
                        f"<td>{esc(p.get('in'))}</td>"
                        f"<td>{esc(texto_schema(p.get('schema'), resolver_esquema))}</td>"
                        f"<td>{'sí' if p.get('required') else 'no'}</td>"
                        f"<td>{esc(p.get('description') or '')}</td></tr>"
                    )
                partes.append("</tbody></table>")

            rb = op.get("requestBody")
            if rb:
                partes.append("<h4>Cuerpo</h4>")
                if rb.get("description"):
                    partes.append(f"<p>{esc(rb['description'])}</p>")
                schema = ((rb.get("content") or {}).get("application/json") or {}).get("schema")
                if schema:
                    ejemplo = schema.get("example")
                    if isinstance(ejemplo, (dict, list)):
                        partes.append(
                            "<pre><code>"
                            + esc(json.dumps(ejemplo, ensure_ascii=False, indent=2))
                            + "</code></pre>"
                        )
                    partes.append(
                        "<p class=\"sub\">Esquema: <code>"
                        + esc(texto_schema(schema, resolver_esquema))
                        + "</code></p>"
                    )

            codeligos = sorted((op.get("responses") or {}).keys())
            if codeligos:
                partes.append(
                    '<h4>Respuestas</h4><table class="campos"><thead><tr>'
                    "<th>Código</th><th>Qué significa</th></tr></thead><tbody>"
                )
                for codigo in codeligos:
                    r = (op.get("responses") or {}).get(codigo) or {}
                    if "$ref" in r:
                        r = respuestas.get(r["$ref"].rsplit("/", 1)[-1]) or {}
                    partes.append(
                        f'<tr><td><code>{esc(codigo)}</code></td>'
                        f"<td>{esc(r.get('description') or '')}</td></tr>"
                    )
                partes.append("</tbody></table>")

            pide_auth = (op.get("security") is not None and op.get("security")) or (
                seguridad_global and not op.get("security") == []
            )
            partes.append(
                '<pre class="curl"><code>export AGENTSITES_API_TOKEN=…\n'
                + esc(curl_ejemplo(metodo, ruta, op, bool(pide_auth)))
                + "</code></pre>"
            )
            partes.append("</details>")
        partes.append("</section>")

    partes.append("<h2>Esquemas</h2>")
    if not esquemas:
        partes.append('<p class="aviso">El contrato no declara esquemas.</p>')
    for nombre, sch in esquemas.items():
        sch = sch or {}
        props = sch.get("properties") or {}
        requeridos = set(sch.get("required") or [])
        partes.append(
            f'<details class="op"><summary><code>{esc(nombre)}</code></summary>'
        )
        if sch.get("description"):
            partes.append(f"<p>{esc(sch['description'])}</p>")
        if props:
            partes.append(
                '<table class="campos"><thead><tr><th>Campo</th><th>Tipo</th>'
                "<th>Obligatorio</th><th>Qué es</th></tr></thead><tbody>"
            )
            for campo, det in props.items():
                det = det or {}
                desc = det.get("description") or ""
                if campo in requeridos and not desc:
                    desc = "(obligatorio)"
                partes.append(
                    f'<tr><td><code>{esc(campo)}</code></td>'
                    f"<td>{esc(texto_schema(det, resolver_esquema))}</td>"
                    f"<td>{'sí' if campo in requeridos else 'no'}</td>"
                    f"<td>{esc(desc)}</td></tr>"
                )
            partes.append("</tbody></table>")
        if "enum" in sch:
            partes.append(
                "<p class=\"sub\">Valores: <code>"
                + esc(" | ".join(str(x) for x in sch["enum"]))
                + "</code></p>"
            )
        partes.append("</details>")

    if respuestas:
        partes.append("<h2>Respuestas reutilizables</h2>")
        for nombre, r in respuestas.items():
            partes.append(
                f'<details class="op"><summary><code>{esc(nombre)}</code></summary>'
                f'<p>{esc((r or {}).get("description") or "")}</p></details>'
            )

    return "\n".join(partes)


def contar_operaciones(spec: dict) -> int:
    total = 0
    for item in (spec.get("paths") or {}).values():
        if not isinstance(item, dict):
            continue
        for m in ORDEN_METODOS:
            if m in item:
                total += 1
    return total


def main() -> int:
    for p in (SPEC, PLANTILLA):
        if not p.exists():
            print(f"no existe: {p}", file=sys.stderr)
            return 1

    spec = cargar_spec()
    cuerpo = generar(spec) or PLANTILLA_VACIA

    salida = PLANTILLA.read_text(encoding="utf-8")
    if "{{CONTENIDO}}" not in salida:
        print("la plantilla no tiene el marcador {{CONTENIDO}}", file=sys.stderr)
        return 1
    salida = salida.replace("{{CONTENIDO}}", cuerpo)
    SALIDA.write_text(salida, encoding="utf-8")

    n_esq = len((spec.get("components") or {}).get("schemas") or {})
    print(
        f"escrito {SALIDA.relative_to(RAIZ)}: "
        f"{contar_operaciones(spec)} operaciones, {n_esq} esquemas, "
        f"{len(salida)} bytes"
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
