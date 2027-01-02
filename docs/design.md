---
version: alpha
name: AgentSites
description: Servidor autoalojado para que agentes de IA publiquen sitios estáticos. Sobrio, de infraestructura.
colors:
  primary: "#12231A"
  secondary: "#4C6155"
  tertiary: "#17704A"
  neutral: "#F5F8F5"
  support: "#B4690E"
  muted: "#4C6155"
  line: "#87998E"
  neutral-dark: "#0E1512"
  primary-on-dark: "#E9F2EC"
  tertiary-on-dark: "#4CCB8F"
  support-on-dark: "#E0A04A"
  muted-on-dark: "#9DB3A6"
  line-on-dark: "#4A5C53"
typography:
  headline:
    fontFamily: Ubuntu Sans Mono
    fontSize: 32px
    fontWeight: 700
    lineHeight: 1.2
  body:
    fontFamily: Carlito
    fontSize: 18px
    fontWeight: 400
    lineHeight: 1.5
  code:
    fontFamily: Ubuntu Sans Mono
    fontSize: 15px
    fontWeight: 400
    lineHeight: 1.5
rounded:
  sm: 4px
  md: 8px
spacing:
  sm: 8px
  md: 16px
  lg: 32px
components:
  page:
    backgroundColor: "{colors.neutral}"
    textColor: "{colors.primary}"
    typography: "{typography.body}"
    padding: "{spacing.lg}"
  title:
    backgroundColor: "{colors.neutral}"
    textColor: "{colors.primary}"
    typography: "{typography.headline}"
  link:
    backgroundColor: "{colors.neutral}"
    textColor: "{colors.tertiary}"
  caption:
    backgroundColor: "{colors.neutral}"
    textColor: "{colors.muted}"
  note:
    backgroundColor: "{colors.neutral}"
    textColor: "{colors.secondary}"
  support-mark:
    backgroundColor: "{colors.support}"
  divider:
    backgroundColor: "{colors.line}"
  code-block:
    backgroundColor: "{colors.primary}"
    textColor: "{colors.neutral}"
    typography: "{typography.code}"
    rounded: "{rounded.sm}"
    padding: "{spacing.md}"
  page-dark:
    backgroundColor: "{colors.neutral-dark}"
    textColor: "{colors.primary-on-dark}"
  link-dark:
    backgroundColor: "{colors.neutral-dark}"
    textColor: "{colors.tertiary-on-dark}"
  caption-dark:
    backgroundColor: "{colors.neutral-dark}"
    textColor: "{colors.muted-on-dark}"
  support-dark:
    backgroundColor: "{colors.neutral-dark}"
    textColor: "{colors.support-on-dark}"
  divider-dark:
    backgroundColor: "{colors.line-on-dark}"
---

## Overview

**«Tus agentes publican. Las llaves siguen contigo.»** Habla a quien autoaloja y trabaja con
agentes. Tono sobrio y confiable: frases cortas y hechos comprobables.

## Colors

Verde «Vía libre»: publicado y en pie.

| Papel | Claro | Oscuro |
|---|---|---|
| Fondo | `neutral` | `neutral-dark` |
| Texto | `primary` | `primary-on-dark` |
| Acento | `tertiary` | `tertiary-on-dark` |
| Apoyo | `support` | `support-on-dark` |
| Texto secundario | `muted` | `muted-on-dark` |
| Líneas | `line` | `line-on-dark` |

- El verde puede leerse como «éxito»: los errores van en rojo, con texto.
- `support` es ámbar para distinguir una segunda ruta o zona. No es para texto corrido.

## Typography

Ubuntu Sans Mono para el rótulo, títulos y código (Ubuntu Font Licence 1.0); Carlito para el texto
(SIL OFL 1.1), de 17 px en adelante porque se ve pequeña. GitHub usa sus propias fuentes en el
README, y la página de la API usa estas solo si el equipo las tiene: no se sirven.

## Layout

Una columna, alineada a la izquierda en documentos y centrada en la cabecera del README. Múltiplos
de 8 px. Los diagramas en horizontal no se leen en un móvil sin ampliar.

## Shapes

Rectángulos macizos y trazos rectos; radio de 4 a 8 px.

El logo son ventanas apiladas, las versiones de un sitio: la actual es maciza y lleva el puntero; las
anteriores quedan en filo. «Agent» va en el color del texto y «Sites» en el acento.

- [logo.svg](assets/logo.svg) sobre fondo claro y [logo-dark.svg](assets/logo-dark.svg) sobre oscuro.
- [logo-card.svg](assets/logo-card.svg), con fondo propio, en el README.
- [logo-mark.svg](assets/logo-mark.svg), el símbolo solo.
- [favicon.svg](assets/favicon.svg), simplificado (sin puntero y con una sola versión anterior) y ajustado a 16 px.

Iconos de interfaz: Phosphor, si algún día hacen falta. Los de los diagramas son los de Trama.

## Do's and Don'ts

- Muestra comandos reales.
- No uses satélite, cohete, robot ni nube como marca.
- No prometas aislamiento que no hay: los sitios comparten origen.

## Diagramas

Los dos diagramas Trama usan [tema-trama.json](tema-trama.json) y las fuentes de
[tema/fonts](tema/fonts), con sus licencias. La de Ubuntu es una conversión a woff2 renombrada como
derivada, como pide su licencia. Se regeneran desde un repo de Trama, uno por `<nombre>`
(`arquitectura` y `accesos`):

```bash
node cli/trama-render.mjs --trama <repo>/docs/<nombre>.trama --view arquitectura \
  --theme-file <repo>/docs/tema-trama.json --name <nombre> --out <carpeta>
```
