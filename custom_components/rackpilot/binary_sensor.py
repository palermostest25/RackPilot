"""Binary sensors."""

from __future__ import annotations

from collections.abc import Callable
from dataclasses import dataclass
from typing import Any

from homeassistant.components.binary_sensor import (
    BinarySensorDeviceClass,
    BinarySensorEntity,
    BinarySensorEntityDescription,
)
from homeassistant.core import HomeAssistant
from homeassistant.helpers.entity_platform import AddConfigEntryEntitiesCallback

from .coordinator import RackPilotConfigEntry
from .entity import CoolerEntity, RackEntity, async_add_per_item


@dataclass(frozen=True, kw_only=True)
class RackBinaryDescription(BinarySensorEntityDescription):
    """A yes or no about the rack."""

    value: Callable[[dict[str, Any]], bool | None]


RACK = (
    RackBinaryDescription(key="armed", value=lambda s: s.get("armed")),
    RackBinaryDescription(key="schedule_armed", value=lambda s: (s.get("routine") or {}).get("armed")),
    RackBinaryDescription(key="outage_armed", value=lambda s: (s.get("outage") or {}).get("armed")),
)


async def async_setup_entry(
    hass: HomeAssistant, entry: RackPilotConfigEntry, async_add_entities: AddConfigEntryEntitiesCallback
) -> None:
    """Set up the binary sensors."""
    c = entry.runtime_data
    async_add_per_item(
        entry, async_add_entities, lambda d: d.coolers, lambda i: [CoolerRunning(c, i, "running"), CoolerProblem(c, i, "problem")]
    )
    if c.data.status is not None:
        entities = []
        for description in RACK:
            entity = RackBinarySensor(c, description.key)
            entity.entity_description = description
            entities.append(entity)
        async_add_entities(entities)


class CoolerRunning(CoolerEntity, BinarySensorEntity):
    """Whether the cooler is on."""

    _attr_device_class = BinarySensorDeviceClass.RUNNING
    needs_plug = True

    @property
    def is_on(self) -> bool | None:
        """Whether it is on, or None while that is not known."""
        return self.cooler.get("on")


class CoolerProblem(CoolerEntity, BinarySensorEntity):
    """Whether RackPilot sees something wrong with the cooler."""

    _attr_device_class = BinarySensorDeviceClass.PROBLEM

    @property
    def is_on(self) -> bool:
        """Whether there is a problem."""
        return not self.cooler.get("reachable") or self.cooler.get("health") not in ("ok", "", None)

    @property
    def extra_state_attributes(self) -> dict[str, Any]:
        """What the problem is."""
        detail = self.cooler.get("health_reason")
        if not detail and not self.cooler.get("reachable"):
            detail = self.cooler.get("reason")
        return {"detail": detail or None}


class RackBinarySensor(RackEntity, BinarySensorEntity):
    """A yes or no about the rack."""

    entity_description: RackBinaryDescription

    @property
    def is_on(self) -> bool | None:
        """The answer, or None when RackPilot has none."""
        return self.entity_description.value(self.status)
