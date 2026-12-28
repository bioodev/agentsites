"""Pruebas de la CLI: tokens con límites y sitios privados (sin red)."""
import contextlib
import io
import os
import tempfile
import unittest
import urllib.error
from unittest import mock

import agentsites


def callado(funcion, *args):
    salida = io.StringIO()
    with contextlib.redirect_stdout(salida), contextlib.redirect_stderr(salida):
        return funcion(*args), salida.getvalue()


def error_http(codigo, cabeceras):
    return urllib.error.HTTPError("u", codigo, "x", cabeceras, io.BytesIO())


class TestTokenCrear(unittest.TestCase):
    def test_dias_y_sitios_van_en_la_peticion(self):
        with tempfile.TemporaryDirectory() as d, mock.patch.object(
            agentsites, "api", return_value=(201, {"token": "agt_x"})
        ) as api:
            ruta = os.path.join(d, "t")
            callado(agentsites.cmd_token_crear, ["agente", ruta, "--dias", "30", "--sitios", "a, b"])
            cuerpo = api.call_args.args[2]
        self.assertEqual(cuerpo["sites"], ["a", "b"])
        self.assertTrue(cuerpo["expires_at"].endswith("Z"))

    def test_sin_opciones_no_limita(self):
        with tempfile.TemporaryDirectory() as d, mock.patch.object(
            agentsites, "api", return_value=(201, {"token": "agt_x"})
        ) as api:
            callado(agentsites.cmd_token_crear, ["agente", os.path.join(d, "t")])
        self.assertEqual(api.call_args.args[2], {"name": "agente"})

    def test_opcion_mal_escrita_no_crea_un_token_sin_limites(self):
        with mock.patch.object(agentsites, "api") as api:
            with self.assertRaises(SystemExit):
                callado(agentsites.cmd_token_crear, ["agente", "t", "--sitio", "a"])
            with self.assertRaises(SystemExit):
                callado(agentsites.cmd_token_crear, ["agente", "t", "--sitios", ""])
        api.assert_not_called()


class TestPrivado(unittest.TestCase):
    def clave(self, d):
        ruta = os.path.join(d, "clave")
        with open(ruta, "w") as f:
            f.write("una-clave-bien-larga\n")
        return ruta

    def test_comprueba_que_el_sitio_pida_clave(self):
        pide = error_http(401, {"WWW-Authenticate": 'Basic realm="x"'})
        with tempfile.TemporaryDirectory() as d, mock.patch.object(
            agentsites, "api", return_value=(204, {})
        ) as api, mock.patch("urllib.request.urlopen", side_effect=pide):
            codigo, salida = callado(agentsites.cmd_privado, ["s", "--archivo", self.clave(d)])
        self.assertEqual(codigo, 0)
        self.assertEqual(api.call_args.args[2], {"password": "una-clave-bien-larga"})
        self.assertNotIn("una-clave-bien-larga", salida)

    def test_falla_si_el_sitio_sigue_abierto(self):
        abierto = mock.MagicMock()
        abierto.__enter__.return_value.status = 200
        with tempfile.TemporaryDirectory() as d, mock.patch.object(
            agentsites, "api", return_value=(204, {})
        ), mock.patch("urllib.request.urlopen", return_value=abierto):
            codigo, salida = callado(agentsites.cmd_privado, ["s", "--archivo", self.clave(d)])
        self.assertEqual(codigo, 1)
        self.assertIn("NO", salida)

    def test_verificar_da_por_bueno_un_sitio_privado(self):
        pide = error_http(401, {"WWW-Authenticate": 'Basic realm="x"'})
        with mock.patch("urllib.request.urlopen", side_effect=pide):
            ok, _ = callado(agentsites.verificar, "s")
        self.assertTrue(ok)


class TestPublicar(unittest.TestCase):
    def test_muestra_lo_omitido_y_los_avisos(self):
        respuesta = {"version": 1, "omitted": ["ca.pem"], "warnings": ["posible clave en app.js"]}
        with tempfile.TemporaryDirectory() as d, \
                mock.patch.object(agentsites, "asegurar_sitio"), \
                mock.patch.object(agentsites, "subir_zip", return_value=(201, respuesta)), \
                mock.patch.object(agentsites, "verificar", return_value=True):
            with open(os.path.join(d, "index.html"), "w") as f:
                f.write("x")
            codigo, salida = callado(agentsites.cmd_publicar, ["s", d])
        self.assertEqual(codigo, 0)
        self.assertIn("ca.pem", salida)
        self.assertIn("posible clave en app.js", salida)


if __name__ == "__main__":
    unittest.main()
