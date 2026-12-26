"""The mode of the cooler."""

from __future__ import annotations

import voluptuous as vol

from homeassistant.components.select import SelectEntity
from homeassistant.core import HomeAssistant
from homeassistant.helpers import config_validation as cv, entity_platform
from homeassistant.helpers.entity_platform import AddConfigEntryEntitiesCallback

from .coordinator import RackPilotConfigEntry
from .entity import CoolerEntity, async_add_per_item


async def async_setup_entry(
    hass: HomeAssistant, entry: RackPilotConfigEntry, async_add_entities: AddConfigEntryEntitiesCallback
) -> None:
    """Set up the mode."""
    c = entry.runtime_data
    async_add_per_item(entry, async_add_entities, lambda d: d.coolers, lambda i: [CoolerMode(c, i, "mode")])
    entity_platform.async_get_current_platform().async_register_entity_service(
        "run_cooler",
        {vol.Required("hours"): vol.All(cv.positive_float, vol.Range(min=0.5, max=24))},
        "async_run",
    )


class CoolerMode(CoolerEntity, SelectEntity):
    """On, off, or by temperature."""

    _attr_options = ["auto", "on", "off"]
    needs_plug = True

    @property
    def current_option(self) -> str | None:
        """The mode."""
        mode = self.cooler.get("mode")
        return mode if mode in self._attr_options else None

    async def async_select_option(self, option: str) -> None:
        """Change the mode."""
        await self.coordinator.async_command(self.cooler_id, option)

    async def async_run(self, hours: float) -> None:
        """Turn on for a while."""
        await self.coordinator.async_command(self.cooler_id, "on", round(hours * 3600))
