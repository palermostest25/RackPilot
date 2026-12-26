"""Validation and unit tests for the Home Assistant custom integration."""

from __future__ import annotations

import ast
import asyncio
from contextlib import asynccontextmanager
import hashlib
import importlib.util
import json
from pathlib import Path
import py_compile
import re
import shutil
import ssl
import struct
import subprocess
import sys
import tempfile
import types
import unittest
from urllib.parse import urlsplit

ROOT = Path(__file__).resolve().parent.parent
COMP = ROOT / "custom_components" / "rackpilot"


def _load_api_module():
    """Import custom_components/rackpilot/api.py with stdlib stubs if aiohttp/yarl are absent."""
    injected: list[str] = []

    if "aiohttp" not in sys.modules:
        aiohttp = types.ModuleType("aiohttp")

        class ClientTimeout:
            def __init__(self, total: float | None = None) -> None:
                self.total = total

        class Fingerprint:
            def __init__(self, digest: bytes) -> None:
                self.fingerprint = digest

            def __eq__(self, other: object) -> bool:
                return isinstance(other, Fingerprint) and self.fingerprint == other.fingerprint

        class ClientError(Exception):
            pass

        class ClientConnectorCertificateError(ClientError):
            pass

        class ServerFingerprintMismatch(ClientError):
            pass

        class ClientSession:
            pass

        aiohttp.ClientTimeout = ClientTimeout
        aiohttp.Fingerprint = Fingerprint
        aiohttp.ClientError = ClientError
        aiohttp.ClientConnectorCertificateError = ClientConnectorCertificateError
        aiohttp.ServerFingerprintMismatch = ServerFingerprintMismatch
        aiohttp.ClientSession = ClientSession
        sys.modules["aiohttp"] = aiohttp
        injected.append("aiohttp")

    if "yarl" not in sys.modules:
        yarl = types.ModuleType("yarl")

        class URL:
            def __init__(self, raw: str) -> None:
                parts = urlsplit(raw)
                self.scheme = parts.scheme.lower()
                self.host = parts.hostname
                try:
                    self.port = parts.port or (443 if self.scheme == "https" else 80 if self.scheme == "http" else None)
                except ValueError as err:
                    raise ValueError(str(err)) from err
                self.user = parts.username
                self.query = parts.query
                self.fragment = parts.fragment

            def origin(self) -> str:
                host = f"[{self.host}]" if self.host and ":" in self.host else self.host
                default = (self.scheme == "https" and self.port == 443) or (self.scheme == "http" and self.port == 80)
                port_part = "" if default or not self.port else f":{self.port}"
                return f"{self.scheme}://{host}{port_part}"

        yarl.URL = URL
        sys.modules["yarl"] = yarl
        injected.append("yarl")

    try:
        spec = importlib.util.spec_from_file_location("rackpilot_ha_api", COMP / "api.py")
        assert spec and spec.loader
        mod = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(mod)
        return mod, sys.modules["aiohttp"]
    finally:
        for name in injected:
            sys.modules.pop(name, None)


class FakeResponse:
    def __init__(self, status: int, payload: object) -> None:
        self.status = status
        self._payload = payload

    async def json(self, content_type=None):
        if isinstance(self._payload, Exception):
            raise self._payload
        return self._payload


class FakeSession:
    def __init__(self, handler) -> None:
        self.calls: list[dict] = []
        self._handler = handler

    @asynccontextmanager
    async def request(self, method: str, url: str, **kwargs):
        call = {"method": method, "url": url, **kwargs}
        self.calls.append(call)
        result = self._handler(call)
        if isinstance(result, Exception):
            raise result
        yield result


class HomeAssistantIntegrationTest(unittest.TestCase):
    def test_py_compile_all_component_files(self) -> None:
        py_files = sorted(COMP.rglob("*.py"))
        self.assertGreaterEqual(len(py_files), 10)
        with tempfile.TemporaryDirectory() as tmp:
            for i, path in enumerate(py_files):
                py_compile.compile(str(path), cfile=str(Path(tmp) / f"{i}.pyc"), doraise=True)

    def test_hacs_and_manifest(self) -> None:
        hacs = json.loads((ROOT / "hacs.json").read_text(encoding="utf-8"))
        manifest = json.loads((COMP / "manifest.json").read_text(encoding="utf-8"))
        web_pkg = json.loads((ROOT / "web" / "package.json").read_text(encoding="utf-8"))

        self.assertEqual(hacs["name"], "RackPilot")
        self.assertTrue(hacs.get("homeassistant"))
        self.assertEqual(manifest["domain"], "rackpilot")
        self.assertEqual(manifest["name"], "RackPilot")
        self.assertTrue(manifest["config_flow"])
        self.assertEqual(manifest["iot_class"], "local_polling")
        self.assertEqual(manifest["integration_type"], "hub")
        self.assertEqual(manifest["version"], web_pkg["version"])
        self.assertTrue(manifest["documentation"].endswith("/docs/HOME-ASSISTANT.md"))
        self.assertTrue((ROOT / "docs" / "HOME-ASSISTANT.md").is_file())

    def test_translations_strings_and_no_private_examples(self) -> None:
        en_text = (COMP / "translations" / "en.json").read_text(encoding="utf-8")
        strings_text = (COMP / "strings.json").read_text(encoding="utf-8")
        self.assertEqual(json.loads(en_text), json.loads(strings_text))

        # No private RFC1918 examples or .lan hostnames anywhere in the integration or docs.
        for path in list(COMP.rglob("*")) + [ROOT / "docs" / "HOME-ASSISTANT.md"]:
            if not path.is_file() or "__pycache__" in path.parts or path.suffix in (".png", ".pyc"):
                continue
            text = path.read_text(encoding="utf-8")
            self.assertNotIn("example.lan", text, f"use example.invalid in {path}")
            self.assertIsNone(re.search(r"\b192\.168\.\d+\.\d+\b", text), f"private IP found in {path}")

    def test_brand_icons_png_dimensions(self) -> None:
        expected = {
            "icon.png": (256, 256),
            "icon@2x.png": (512, 512),
        }
        for filename, dims in expected.items():
            raw = (COMP / "brand" / filename).read_bytes()
            self.assertEqual(raw[:8], b"\x89PNG\r\n\x1a\n", f"{filename} is not a PNG")
            self.assertEqual(raw[12:16], b"IHDR")
            width, height = struct.unpack(">II", raw[16:24])
            self.assertEqual((width, height), dims, f"{filename} has wrong dimensions")

    def test_services_yaml_and_entity_keys(self) -> None:
        en = json.loads((COMP / "translations" / "en.json").read_text(encoding="utf-8"))
        icons = json.loads((COMP / "icons.json").read_text(encoding="utf-8"))
        services_raw = (COMP / "services.yaml").read_text(encoding="utf-8")
        self.assertIn("run_cooler:", services_raw)
        self.assertIn("integration: rackpilot", services_raw)
        self.assertIn("domain: select", services_raw)
        self.assertIn("run_cooler", en["services"])
        self.assertIn("run_cooler", icons["services"])

        try:
            import yaml  # type: ignore

            parsed = yaml.safe_load(services_raw)
            self.assertEqual(parsed["run_cooler"]["target"]["entity"]["integration"], "rackpilot")
            self.assertEqual(parsed["run_cooler"]["target"]["entity"]["domain"], "select")
            num = parsed["run_cooler"]["fields"]["hours"]["selector"]["number"]
            self.assertEqual((num["min"], num["max"], num["step"]), (0.5, 24, 0.5))
        except ImportError:
            pass

        # Verify every translation key referenced in entity platforms exists in translations/en.json.
        expected_entities = {
            "sensor": {
                "temperature", "power", "energy_today", "energy_month", "reason", "runs_until",
                "next_shutdown", "next_start", "guests_running", "activity", "version", "host",
            },
            "binary_sensor": {"running", "problem", "armed", "schedule_armed", "outage_armed"},
            "select": {"mode"},
            "button": {"run_2h"},
            "switch": {"automatic_rule"},
            "number": {"on_above", "off_at", "minimum_run"},
        }
        for platform, keys in expected_entities.items():
            self.assertEqual(set(en["entity"][platform].keys()), keys, f"mismatch in {platform} translations")
            # Confirm each platform file parses cleanly and references its keys.
            tree = ast.parse((COMP / f"{platform}.py").read_text(encoding="utf-8"))
            literals = {n.value for n in ast.walk(tree) if isinstance(n, ast.Constant) and isinstance(n.value, str)}
            self.assertTrue(keys.issubset(literals), f"{platform}.py missing expected keys: {keys - literals}")

        # Verify every error/abort key referenced in config_flow.py exists in en.json.
        cf_text = (COMP / "config_flow.py").read_text(encoding="utf-8")
        for err_key in ("invalid_url", "invalid_auth", "cannot_connect", "certificate_changed", "unknown_answer"):
            self.assertIn(err_key, en["config"]["error"])
            self.assertIn(f'"{err_key}"', cf_text)

    def test_normalize_url(self) -> None:
        api, _ = _load_api_module()
        self.assertEqual(api.normalize_url("rackpilot.example.invalid:8787"), "https://rackpilot.example.invalid:8787")
        self.assertEqual(api.normalize_url(" https://rackpilot.example.invalid:8787/ "), "https://rackpilot.example.invalid:8787")
        self.assertEqual(api.normalize_url("http://192.0.2.10:8787"), "http://192.0.2.10:8787")
        for bad in (
            "",
            "ftp://rackpilot.example.invalid",
            "https://user:pass@rackpilot.example.invalid:8787",
            "https://rackpilot.example.invalid:8787?foo=1",
            "https://rackpilot.example.invalid:8787#frag",
        ):
            with self.assertRaises(ValueError, msg=f"expected ValueError for {bad!r}"):
                api.normalize_url(bad)

    def test_client_requests_errors_and_no_retry(self) -> None:
        api, aiohttp_mod = _load_api_module()

        async def run() -> None:
            fp = "ab" * 32
            session = FakeSession(
                lambda c: FakeResponse(200, {"schema": "rackpilot.climate/v1", "devices": [{"id": "coolzy"}]})
                if c["url"].endswith("/api/v1/climate")
                else FakeResponse(200, {"schema": "rackpilot.status/v1", "armed": True, "hosts": []})
                if c["url"].endswith("/api/v1/status")
                else FakeResponse(200, {"id": "coolzy", "on": True})
            )
            client = api.RackPilotClient(session, "https://rackpilot.example.invalid:8787", "tok123", fp)

            devices = await client.climate()
            self.assertEqual(devices, [{"id": "coolzy"}])
            self.assertEqual(session.calls[0]["headers"]["Authorization"], "Bearer tok123")
            self.assertFalse(session.calls[0]["allow_redirects"])
            self.assertEqual(session.calls[0]["ssl"], aiohttp_mod.Fingerprint(bytes.fromhex(fp)))

            status = await client.status()
            self.assertEqual(status["schema"], "rackpilot.status/v1")

            await client.command("coolzy", "on", 7200)
            self.assertEqual(session.calls[-1]["method"], "POST")
            self.assertEqual(session.calls[-1]["json"], {"command": "on", "run_sec": 7200})

            await client.command("coolzy", "auto")
            self.assertEqual(session.calls[-1]["json"], {"command": "auto"})

            await client.rule("coolzy", on_above_c=31.5, auto_armed=True)
            self.assertEqual(session.calls[-1]["method"], "PUT")
            self.assertEqual(session.calls[-1]["json"], {"on_above_c": 31.5, "auto_armed": True})

            # Climate-only token: HTTP 403 on /status returns None.
            s403 = FakeSession(lambda _: FakeResponse(403, {"error": "forbidden"}))
            c403 = api.RackPilotClient(s403, "https://rackpilot.example.invalid:8787", "tok")
            self.assertIsNone(await c403.status())

            # Bad status schema is rejected.
            sbad = FakeSession(lambda _: FakeResponse(200, {"schema": "other/v1"}))
            cbad = api.RackPilotClient(sbad, "https://rackpilot.example.invalid:8787", "tok")
            with self.assertRaises(api.RackPilotError):
                await cbad.status()
            with self.assertRaises(api.RackPilotError):
                await cbad.climate()

            # 401 -> InvalidAuth.
            s401 = FakeSession(lambda _: FakeResponse(401, {"error": "revoked"}))
            with self.assertRaises(api.InvalidAuth):
                await api.RackPilotClient(s401, "https://rackpilot.example.invalid:8787", "tok").climate()

            # Certificate error -> CertificateProblem.
            scert = FakeSession(lambda _: aiohttp_mod.ServerFingerprintMismatch())
            with self.assertRaises(api.CertificateProblem):
                await api.RackPilotClient(scert, "https://rackpilot.example.invalid:8787", "tok", fp).climate()

            # Command failure MUST NOT be retried (safety rule: never replay ambiguous commands).
            sfail = FakeSession(lambda _: TimeoutError("timed out"))
            with self.assertRaises(api.CannotConnect):
                await api.RackPilotClient(sfail, "https://rackpilot.example.invalid:8787", "tok").command("coolzy", "on", 3600)
            self.assertEqual(len(sfail.calls), 1)

        asyncio.run(run())

    def test_fetch_fingerprint_real_tls(self) -> None:
        if not shutil.which("openssl"):
            self.skipTest("openssl not installed")
        api, _ = _load_api_module()

        with tempfile.TemporaryDirectory() as tmp:
            cert_path = Path(tmp) / "cert.pem"
            key_path = Path(tmp) / "key.pem"
            subprocess.run(
                [
                    "openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes",
                    "-keyout", str(key_path), "-out", str(cert_path),
                    "-days", "1", "-subj", "/CN=rackpilot.example.invalid",
                ],
                check=True,
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
            )
            der = subprocess.check_output(["openssl", "x509", "-in", str(cert_path), "-outform", "DER"])
            expected = hashlib.sha256(der).hexdigest()

            async def run() -> None:
                ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
                ctx.load_cert_chain(certfile=str(cert_path), keyfile=str(key_path))

                async def handle(_reader, writer):
                    writer.close()
                    try:
                        await writer.wait_closed()
                    except OSError:
                        pass

                server = await asyncio.start_server(handle, "127.0.0.1", 0, ssl=ctx)
                port = server.sockets[0].getsockname()[1]
                try:
                    got = await api.fetch_fingerprint(f"https://127.0.0.1:{port}")
                    self.assertEqual(got, expected)
                finally:
                    server.close()
                    await server.wait_closed()

                # Closed port raises CannotConnect.
                with self.assertRaises(api.CannotConnect):
                    await api.fetch_fingerprint(f"https://127.0.0.1:{port}")

            asyncio.run(run())


if __name__ == "__main__":
    unittest.main()
