"""RackPilot: the rack cooler, and what the rack is about to do."""

from __future__ import annotations

from homeassistant.const import CONF_TOKEN, CONF_URL, Platform
from homeassistant.core import HomeAssistant
from homeassistant.helpers.aiohttp_client import async_get_clientsession
from homeassistant.helpers.device_registry import DeviceEntry

from .api import RackPilotClient
from .const import CONF_FINGERPRINT, DOMAIN
from .coordinator import RackPilotConfigEntry, RackPilotCoordinator

PLATFORMS = [Platform.BINARY_SENSOR, Platform.BUTTON, Platform.NUMBER, Platform.SELECT, Platform.SENSOR, Platform.SWITCH]


async def async_setup_entry(hass: HomeAssistant, entry: RackPilotConfigEntry) -> bool:
    """Set up RackPilot."""
    client = RackPilotClient(
        async_get_clientsession(hass), entry.data[CONF_URL], entry.data[CONF_TOKEN], entry.data.get(CONF_FINGERPRINT)
    )
    coordinator = RackPilotCoordinator(hass, entry, client)
    await coordinator.async_config_entry_first_refresh()
    entry.runtime_data = coordinator
    await hass.config_entries.async_forward_entry_setups(entry, PLATFORMS)
    return True


async def async_unload_entry(hass: HomeAssistant, entry: RackPilotConfigEntry) -> bool:
    """Unload RackPilot."""
    return await hass.config_entries.async_unload_platforms(entry, PLATFORMS)


async def async_remove_config_entry_device(hass: HomeAssistant, entry: RackPilotConfigEntry, device: DeviceEntry) -> bool:
    """Let a cooler that RackPilot no longer has be deleted."""
    known = {(DOMAIN, entry.entry_id)} | {(DOMAIN, f"{entry.entry_id}_{c}") for c in entry.runtime_data.data.coolers}
    return not device.identifiers & known
