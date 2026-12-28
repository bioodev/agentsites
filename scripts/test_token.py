"""De dónde lee la CLI el token: variable, archivo y llavero, en ese orden."""
import contextlib
import io
import os
import subprocess
import unittest
from unittest import mock

import agentsites


class TestToken(unittest.TestCase):
    def llavero(self, salida, codigo=0):
        return mock.patch.object(agentsites.subprocess, "run",
                                 return_value=subprocess.CompletedProcess([], codigo, salida, ""))

    def setUp(self):
        sin_variable = mock.patch.dict(os.environ)
        sin_variable.start()
        os.environ.pop("AGENTSITES_API_TOKEN", None)
        os.environ.pop("AGENTSITES_TOKEN_FILE", None)
        self.addCleanup(sin_variable.stop)

    def test_sin_archivo_usa_el_llavero(self):
        with mock.patch.object(agentsites, "TOKEN_FILE", "/no/existe"), self.llavero("clave\n"):
            self.assertEqual(agentsites.token(), "clave")

    def test_sin_archivo_ni_llavero_explica_donde_buscar(self):
        with mock.patch.object(agentsites, "TOKEN_FILE", "/no/existe"), self.llavero("", 1):
            with self.assertRaisesRegex(SystemExit, "llavero"):
                agentsites.token()

    def test_token_file_definido_no_cae_al_llavero(self):
        # Una ruta mal escrita no puede convertir a un agente en administrador.
        with mock.patch.dict(os.environ, {"AGENTSITES_TOKEN_FILE": "/no/existe"}), \
                mock.patch.object(agentsites, "TOKEN_FILE", "/no/existe"), self.llavero("admin\n") as run:
            with self.assertRaisesRegex(SystemExit, "AGENTSITES_TOKEN_FILE"):
                agentsites.token()
        run.assert_not_called()

    def avisos(self, es_terminal):
        salida = io.StringIO()
        salida.isatty = lambda: es_terminal
        with mock.patch.object(agentsites, "TOKEN_FILE", "/no/existe"), self.llavero("clave\n"), \
                mock.patch.object(agentsites, "AVISADO", False), contextlib.redirect_stderr(salida):
            agentsites.token()
            agentsites.token()
        return salida.getvalue()

    def test_avisa_una_vez_del_llavero_si_no_hay_terminal(self):
        self.assertEqual(self.avisos(False).count("llavero"), 1)

    def test_en_una_terminal_no_avisa(self):
        self.assertEqual(self.avisos(True), "")


if __name__ == "__main__":
    unittest.main()
