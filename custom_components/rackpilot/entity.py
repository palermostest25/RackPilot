"""Base entities."""

from __future__ import annotations

from collections.abc import Callable
from typing import Any

from homeassistant.const import CONF_URL
from homeassistant.core import callback
from homeassistant.helpers.device_registry import DeviceEntryType, DeviceInfo
from homeassistant.helpers.entity import Entity
from homeassistant.helpers.entity_platform import AddConfigEntryEntitiesCallback
from homeassistant.helpers.update_coordinator import CoordinatorEntity

from .const import DOMAIN
from .coordinator import RackPilotConfigEntry, RackPilotCoordinator, RackPilotData


class RackEntity(CoordinatorEntity[RackPilotCoordinator]):
    """Something about the whole rack."""

    _attr_has_entity_name = True

    def __init__(self, coordinator: RackPilotCoordinator, key: str) -> None:
        super().__init__(coordinator)
        entry = coordinator.config_entry
        self._attr_translation_key = key
        self._attr_unique_id = f"{entry.entry_id}_{key}"
        self._attr_device_info = DeviceInfo(
            identifiers={(DOMAIN, entry.entry_id)},
            name="RackPilot",
            manufacturer="RackPilot",
            configuration_url=entry.data[CONF_URL],
            entry_type=DeviceEntryType.SERVICE,
            sw_version=(coordinator.data.status or {}).get("version"),
        )

    @property
    def status(self) -> dict[str, Any]:
        """The last rack status."""
        return self.coordinator.data.status or {}

    @property
    def available(self) -> bool:
        """Whether the last poll had a rack status."""
        return super().available and self.coordinator.data.status is not None


class CoolerEntity(CoordinatorEntity[RackPilotCoordinator]):
    """Something about one cooler."""

    _attr_has_entity_name = True
    needs_plug = False  # whether it is only true while the smart plug answers

    def __init__(self, coordinator: RackPilotCoordinator, cooler_id: str, key: str) -> None:
        super().__init__(coordinator)
        entry = coordinator.config_entry
        self.cooler_id = cooler_id
        self._attr_translation_key = key
        self._attr_unique_id = f"{entry.entry_id}_{cooler_id}_{key}"
        cooler = coordinator.data.coolers[cooler_id]
        device_info = DeviceInfo(
            identifiers={(DOMAIN, f"{entry.entry_id}_{cooler_id}")},
            name=cooler["name"],
            model=cooler.get("model") or None,
            configuration_url=entry.data[CONF_URL],
        )
        if coordinator.data.status is not None:
            device_info["via_device"] = (DOMAIN, entry.entry_id)
        self._attr_device_info = device_info

    @property
    def cooler(self) -> dict[str, Any]:
        """The last state of this cooler."""
        return self.coordinator.data.coolers.get(self.cooler_id, {})

    @property
    def available(self) -> bool:
        """Whether RackPilot still has this cooler, and its plug answers if that matters."""
        return super().available and bool(self.cooler) and (not self.needs_plug or bool(self.cooler.get("reachable")))


@callback
def async_add_per_item(
    entry: RackPilotConfigEntry,
    async_add_entities: AddConfigEntryEntitiesCallback,
    items: Callable[[RackPilotData], dict[str, Any]],
    create: Callable[[str], list[Entity]],
) -> None:
    """Add entities for each cooler or host, also for those that appear later."""
    known: set[str] = set()

    @callback
    def add() -> None:
        new = [key for key in items(entry.runtime_data.data) if key not in known]
        known.update(new)
        if new:
            async_add_entities([entity for key in new for entity in create(key)])

    add()
    entry.async_on_unload(entry.runtime_data.async_add_listener(add))
