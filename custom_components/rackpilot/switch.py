"""Whether the cooler may switch itself."""

from __future__ import annotations

from typing import Any

from homeassistant.components.switch import SwitchEntity
from homeassistant.const import EntityCategory
from homeassistant.core import HomeAssistant
from homeassistant.helpers.entity_platform import AddConfigEntryEntitiesCallback

from .coordinator import RackPilotConfigEntry
from .entity import CoolerEntity, async_add_per_item


async def async_setup_entry(
    hass: HomeAssistant, entry: RackPilotConfigEntry, async_add_entities: AddConfigEntryEntitiesCallback
) -> None:
    """Set up the switch."""
    c = entry.runtime_data
    async_add_per_item(
        entry,
        async_add_entities,
        lambda d: {k: v for k, v in d.coolers.items() if v.get("can_configure")},
        lambda i: [AutomaticRule(c, i, "automatic_rule")],
    )


class AutomaticRule(CoolerEntity, SwitchEntity):
    """The temperature rule."""

    _attr_entity_category = EntityCategory.CONFIG

    @property
    def is_on(self) -> bool | None:
        """Whether the rule is in force."""
        return self.cooler.get("auto_armed")

    async def async_turn_on(self, **kwargs: Any) -> None:
        """Let the rule switch the cooler."""
        await self.coordinator.async_rule(self.cooler_id, auto_armed=True)

    async def async_turn_off(self, **kwargs: Any) -> None:
        """Leave the cooler to people."""
        await self.coordinator.async_rule(self.cooler_id, auto_armed=False)
