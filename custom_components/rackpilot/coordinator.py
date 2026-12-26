"""Polls RackPilot."""

from __future__ import annotations

from dataclasses import dataclass, field
from datetime import timedelta
import logging
from typing import Any

from homeassistant.config_entries import ConfigEntry
from homeassistant.core import HomeAssistant
from homeassistant.exceptions import ConfigEntryAuthFailed, HomeAssistantError
from homeassistant.helpers.update_coordinator import DataUpdateCoordinator, UpdateFailed

from .api import CertificateProblem, InvalidAuth, RackPilotClient, RackPilotError
from .const import DOMAIN

_LOGGER = logging.getLogger(__name__)

type RackPilotConfigEntry = ConfigEntry[RackPilotCoordinator]


@dataclass
class RackPilotData:
    """One poll. Status is None when the token only covers the cooler."""

    coolers: dict[str, dict[str, Any]] = field(default_factory=dict)
    status: dict[str, Any] | None = None

    @property
    def hosts(self) -> dict[str, dict[str, Any]]:
        """The servers in the routine, by id."""
        return {h["id"]: h for h in (self.status or {}).get("hosts") or []}


class RackPilotCoordinator(DataUpdateCoordinator[RackPilotData]):
    """Reads the coolers and the rack status."""

    config_entry: RackPilotConfigEntry

    def __init__(self, hass: HomeAssistant, entry: RackPilotConfigEntry, client: RackPilotClient) -> None:
        super().__init__(hass, _LOGGER, config_entry=entry, name=DOMAIN, update_interval=timedelta(seconds=30))
        self.client = client

    async def _async_update_data(self) -> RackPilotData:
        try:
            coolers = await self.client.climate()
            status = await self.client.status()
        except (InvalidAuth, CertificateProblem) as err:
            raise ConfigEntryAuthFailed(str(err)) from err
        except RackPilotError as err:
            raise UpdateFailed(str(err)) from err
        return RackPilotData({c["id"]: c for c in coolers}, status)

    async def async_command(self, cooler: str, command: str, run_sec: int | None = None) -> None:
        """Send a command and show the state RackPilot answers with."""
        await self._async_send(cooler, self.client.command(cooler, command, run_sec))

    async def async_rule(self, cooler: str, **changes: Any) -> None:
        """Change the rule and show the state RackPilot answers with."""
        await self._async_send(cooler, self.client.rule(cooler, **changes))

    async def _async_send(self, cooler: str, request: Any) -> None:
        try:
            snapshot = await request
        except RackPilotError as err:
            await self.async_request_refresh()  # it may have arrived all the same
            raise HomeAssistantError(f"RackPilot: {err}") from err
        self.async_set_updated_data(RackPilotData({**self.data.coolers, cooler: snapshot}, self.data.status))
