"""Pruebas de la CLI agentsites: qué archivos se empaquetan y se suben.

Ejecutar desde la raíz del repo:
    PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s scripts -p 'test_*.py'
"""
import os
import tempfile
import unittest
import zipfile

import agentsites

FICHEROS = {
    "index.html": "<h1>hola</h1>",
    ".env": "SECRETO=1",
    ".npmrc": "token=x",
    ".git/config": "[core]",
    "sub/.env": "OTRO=2",
    ".well-known/a.txt": "publico",
    ".well-known/.env": "oculto",
}
ESPERADOS = [".well-known/a.txt", "index.html"]


class TestEsOculto(unittest.TestCase):
    def test_oculto_y_excepcion_well_known(self):
        self.assertTrue(agentsites.es_oculto(".env"))
        self.assertTrue(agentsites.es_oculto(".git"))
        self.assertFalse(agentsites.es_oculto(".well-known"))
        self.assertFalse(agentsites.es_oculto("index.html"))


class TestEmpaquetar(unittest.TestCase):
    def test_carpeta_sin_ocultos(self):
        with tempfile.TemporaryDirectory() as carpeta:
            for rel, contenido in FICHEROS.items():
                ruta = os.path.join(carpeta, rel)
                os.makedirs(os.path.dirname(ruta), exist_ok=True)
                with open(ruta, "w") as f:
                    f.write(contenido)
            zip_path, n = agentsites.empaquetar(carpeta)
            try:
                with zipfile.ZipFile(zip_path) as z:
                    self.assertEqual(sorted(z.namelist()), ESPERADOS)
                self.assertEqual(n, len(ESPERADOS))
            finally:
                os.unlink(zip_path)


class TestLimpiarZip(unittest.TestCase):
    def _zip(self, entradas):
        fd, ruta = tempfile.mkstemp(suffix=".zip")
        os.close(fd)
        with zipfile.ZipFile(ruta, "w") as z:
            for nombre, contenido in entradas.items():
                z.writestr(nombre, contenido)
        self.addCleanup(lambda: os.path.exists(ruta) and os.unlink(ruta))
        return ruta

    def test_zip_con_ocultos_crea_copia_limpia(self):
        original = self._zip(FICHEROS)
        limpio, omitidos = agentsites.limpiar_zip(original)
        self.addCleanup(lambda: os.path.exists(limpio) and os.unlink(limpio))
        self.assertNotEqual(limpio, original)
        self.assertEqual(omitidos, 5)
        with zipfile.ZipFile(limpio) as z:
            self.assertEqual(sorted(z.namelist()), ESPERADOS)
            self.assertEqual(z.read(".well-known/a.txt"), b"publico")
        # El zip del usuario queda intacto.
        with zipfile.ZipFile(original) as z:
            self.assertEqual(len(z.namelist()), len(FICHEROS))

    def test_zip_limpio_devuelve_la_misma_ruta(self):
        original = self._zip({"index.html": "x", ".well-known/a.txt": "y"})
        ruta, omitidos = agentsites.limpiar_zip(original)
        self.assertEqual(ruta, original)
        self.assertEqual(omitidos, 0)


if __name__ == "__main__":
    unittest.main()
