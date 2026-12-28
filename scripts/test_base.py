"""El token solo viaja por https, salvo hacia el propio equipo."""
import unittest
from unittest import mock

import agentsites


class TestBase(unittest.TestCase):
    def revisar(self, base):
        with mock.patch.object(agentsites, "BASE", base):
            return agentsites.base_segura()

    def test_https_y_loopback_valen(self):
        for base in ("https://sites.example.com", "http://localhost:8080", "http://127.0.0.1:8080"):
            self.assertEqual(self.revisar(base).geturl(), base)

    def test_http_hacia_fuera_se_rechaza(self):
        for base in ("http://sites.example.com", "http://192.168.1.20:8080", "http://localhost.example.com"):
            with self.assertRaisesRegex(SystemExit, "https"):
                self.revisar(base)


if __name__ == "__main__":
    unittest.main()
