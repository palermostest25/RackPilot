"""Client for the part of RackPilot's API that a service token may use."""

from __future__ import annotations

import asyncio
import hashlib
import ssl
from typing import Any
from urllib.parse import quote

import aiohttp
from yarl import URL

TIMEOUT = aiohttp.ClientTimeout(total=20)
COMMAND_TIMEOUT = aiohttp.ClientTimeout(total=45)


class RackPilotError(Exception):
    """RackPilot refused a request, or answered something unusable."""


class CannotConnect(RackPilotError):
    """RackPilot did not answer."""


class CertificateProblem(RackPilotError):
    """The certificate is not trusted, or is not the accepted one."""


class InvalidAuth(RackPilotError):
    """The token is wrong or was revoked."""


class NotAllowed(RackPilotError):
    """The token is good, but not for this."""


def normalize_url(value: str) -> str:
    """Scheme, host and port of what was typed. Raises ValueError."""
    value = value.strip()
    if "://" not in value:
        value = "https://" + value
    url = URL(value)
    if url.scheme not in ("http", "https") or not url.host or url.user or url.query or url.fragment:
        raise ValueError("not an http(s) address")
    return str(url.origin()).rstrip("/")


async def fetch_fingerprint(base: str) -> str:
    """SHA-256 of the certificate that the server shows, without trusting it."""
    url = URL(base)
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    context.check_hostname = False
    context.verify_mode = ssl.CERT_NONE
    try:
        async with asyncio.timeout(10):
            _, writer = await asyncio.open_connection(url.host, url.port or 443, ssl=context)
    except (OSError, TimeoutError) as err:
        raise CannotConnect(str(err)) from err
    try:
        ssl_obj = writer.get_extra_info("ssl_object")
        cert = ssl_obj.getpeercert(binary_form=True) if ssl_obj else None
    finally:
        writer.close()
        try:
            await writer.wait_closed()
        except OSError:
            pass
    if not cert:
        raise CannotConnect("server sent no certificate")
    return hashlib.sha256(cert).hexdigest()


class RackPilotClient:
    """Reads the rack, and drives the cooler."""

    def __init__(self, session: aiohttp.ClientSession, base: str, token: str, fingerprint: str | None = None) -> None:
        self._session = session
        self._base = base
        self._headers = {"Authorization": f"Bearer {token}"}
        self._ssl: Any = aiohttp.Fingerprint(bytes.fromhex(fingerprint)) if fingerprint else True

    async def _request(self, method: str, path: str, body: dict | None = None) -> dict[str, Any]:
        try:
            async with self._session.request(
                method,
                f"{self._base}/api/v1/{path}",
                json=body,
                headers=self._headers,
                ssl=self._ssl,
                timeout=TIMEOUT if body is None else COMMAND_TIMEOUT,
                allow_redirects=False,
            ) as resp:
                try:
                    data = await resp.json(content_type=None)
                except ValueError:
                    data = None
                status = resp.status
        except (aiohttp.ClientConnectorCertificateError, aiohttp.ServerFingerprintMismatch) as err:
            raise CertificateProblem("the certificate is not trusted") from err
        except (aiohttp.ClientError, TimeoutError) as err:
            raise CannotConnect(str(err) or type(err).__name__) from err
        message = data.get("error") if isinstance(data, dict) else None
        if status == 401:
            raise InvalidAuth(message or "invalid token")
        if status == 403:
            raise NotAllowed(message or "not allowed")
        if status != 200 or not isinstance(data, dict):
            raise RackPilotError(message or f"unexpected answer (HTTP {status})")
        return data

    async def climate(self) -> list[dict[str, Any]]:
        """The coolers."""
        data = await self._request("GET", "climate")
        if data.get("schema") != "rackpilot.climate/v1":
            raise RackPilotError("this is not a RackPilot this integration knows")
        return data.get("devices") or []

    async def status(self) -> dict[str, Any] | None:
        """The rack, or None when the token or the version does not offer it."""
        try:
            data = await self._request("GET", "status")
        except NotAllowed:
            return None
        if data.get("schema") != "rackpilot.status/v1":
            raise RackPilotError("unexpected rack status format")
        return data

    async def command(self, cooler: str, command: str, run_sec: int | None = None) -> dict[str, Any]:
        """Turn a cooler on or off, or leave it to the rule. Sent once, never repeated."""
        body: dict[str, Any] = {"command": command}
        if run_sec:
            body["run_sec"] = run_sec
        return await self._request("POST", f"climate/{quote(cooler, safe='')}/command", body)

    async def rule(self, cooler: str, **changes: Any) -> dict[str, Any]:
        """Change when the cooler turns itself on and off."""
        return await self._request("PUT", f"climate/{quote(cooler, safe='')}/rule", changes)
