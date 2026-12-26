"""Runs the cooler for two hours."""

from __future__ import annotations

from homeassistant.components.button import ButtonEntity
from homeassistant.core import HomeAssistant
from homeassistant.helpers.entity_platform import AddConfigEntryEntitiesCallback

from .coordinator import RackPilotConfigEntry
from .entity import CoolerEntity, async_add_per_item


async def async_setup_entry(
    hass: HomeAssistant, entry: RackPilotConfigEntry, async_add_entities: AddConfigEntryEntitiesCallback
) -> None:
    """Set up the button."""
    c = entry.runtime_data
    async_add_per_item(
        entry,
        async_add_entities,
        lambda d: {k: v for k, v in d.coolers.items() if v.get("can_run_timer")},
        lambda i: [RunTwoHours(c, i, "run_2h")],
    )


class RunTwoHours(CoolerEntity, ButtonEntity):
    """Turns the cooler on for two hours; the rule takes over after that."""

    needs_plug = True

    async def async_press(self) -> None:
        """Turn it on."""
        await self.coordinator.async_command(self.cooler_id, "on", 7200)
