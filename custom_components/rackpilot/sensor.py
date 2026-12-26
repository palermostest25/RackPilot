"""Sensors."""

from __future__ import annotations

from collections.abc import Callable
from dataclasses import dataclass
from datetime import datetime
from typing import Any

from homeassistant.components.sensor import SensorDeviceClass, SensorEntity, SensorEntityDescription, SensorStateClass
from homeassistant.const import EntityCategory, UnitOfEnergy, UnitOfPower, UnitOfTemperature
from homeassistant.core import HomeAssistant
from homeassistant.helpers.entity_platform import AddConfigEntryEntitiesCallback
from homeassistant.util import dt as dt_util

from .coordinator import RackPilotConfigEntry, RackPilotCoordinator
from .entity import CoolerEntity, RackEntity, async_add_per_item

HOST_STATES = ["on", "ready", "booting", "stopping", "off", "unreachable", "unknown"]


def _time(value: str | None) -> datetime | None:
    return dt_util.parse_datetime(value) if value else None


@dataclass(frozen=True, kw_only=True)
class CoolerSensorDescription(SensorEntityDescription):
    """A sensor of a cooler."""

    value: Callable[[dict[str, Any]], Any]
    needs_plug: bool = False


@dataclass(frozen=True, kw_only=True)
class RackSensorDescription(SensorEntityDescription):
    """A sensor of the rack."""

    value: Callable[[dict[str, Any]], Any]


COOLER = (
    CoolerSensorDescription(
        key="temperature",
        device_class=SensorDeviceClass.TEMPERATURE,
        state_class=SensorStateClass.MEASUREMENT,
        native_unit_of_measurement=UnitOfTemperature.CELSIUS,
        value=lambda c: None if c.get("temperature_stale") else c.get("temperature_c"),
    ),
    CoolerSensorDescription(
        key="power",
        device_class=SensorDeviceClass.POWER,
        state_class=SensorStateClass.MEASUREMENT,
        native_unit_of_measurement=UnitOfPower.WATT,
        value=lambda c: c.get("power_w"),
        needs_plug=True,
    ),
    CoolerSensorDescription(
        key="energy_today",
        device_class=SensorDeviceClass.ENERGY,
        state_class=SensorStateClass.TOTAL_INCREASING,
        native_unit_of_measurement=UnitOfEnergy.WATT_HOUR,
        suggested_unit_of_measurement=UnitOfEnergy.KILO_WATT_HOUR,
        suggested_display_precision=2,
        value=lambda c: c.get("today_wh"),
    ),
    CoolerSensorDescription(
        key="energy_month",
        device_class=SensorDeviceClass.ENERGY,
        state_class=SensorStateClass.TOTAL_INCREASING,
        native_unit_of_measurement=UnitOfEnergy.WATT_HOUR,
        suggested_unit_of_measurement=UnitOfEnergy.KILO_WATT_HOUR,
        suggested_display_precision=1,
        value=lambda c: c.get("month_wh"),
    ),
    CoolerSensorDescription(key="reason", value=lambda c: (c.get("reason") or "")[:255] or None),
    CoolerSensorDescription(
        key="runs_until",
        device_class=SensorDeviceClass.TIMESTAMP,
        value=lambda c: _time(c.get("run_until") or (c.get("min_on_until") if c.get("on") else None)),
        needs_plug=True,
    ),
)

RACK = (
    RackSensorDescription(
        key="next_shutdown",
        device_class=SensorDeviceClass.TIMESTAMP,
        value=lambda s: _time(((s.get("routine") or {}).get("next") or {}).get("at")),
    ),
    RackSensorDescription(
        key="next_start",
        device_class=SensorDeviceClass.TIMESTAMP,
        value=lambda s: _time(
            (s.get("asleep") or {}).get("wake_at") or ((s.get("routine") or {}).get("next") or {}).get("wake_at")
        ),
    ),
    RackSensorDescription(
        key="guests_running",
        state_class=SensorStateClass.MEASUREMENT,
        value=lambda s: (s.get("guests") or {}).get("running"),
    ),
    RackSensorDescription(
        key="activity",
        device_class=SensorDeviceClass.ENUM,
        options=["idle", "shutdown", "startup", "asleep", "other"],
        value=lambda s: (
            (k if (k := s["job"].get("kind")) in ("shutdown", "startup") else "other")
            if s.get("job")
            else "asleep"
            if s.get("asleep")
            else "idle"
        ),
    ),
    RackSensorDescription(
        key="version", entity_category=EntityCategory.DIAGNOSTIC, value=lambda s: s.get("version")
    ),
)


async def async_setup_entry(
    hass: HomeAssistant, entry: RackPilotConfigEntry, async_add_entities: AddConfigEntryEntitiesCallback
) -> None:
    """Set up the sensors."""
    c = entry.runtime_data
    async_add_per_item(entry, async_add_entities, lambda d: d.coolers, lambda i: [CoolerSensor(c, i, x) for x in COOLER])
    if c.data.status is not None:
        async_add_entities(RackSensor(c, x) for x in RACK)
        async_add_per_item(entry, async_add_entities, lambda d: d.hosts, lambda i: [HostSensor(c, i)])


class CoolerSensor(CoolerEntity, SensorEntity):
    """A reading of a cooler."""

    entity_description: CoolerSensorDescription

    def __init__(self, coordinator: RackPilotCoordinator, cooler_id: str, description: CoolerSensorDescription) -> None:
        super().__init__(coordinator, cooler_id, description.key)
        self.entity_description = description
        self.needs_plug = description.needs_plug

    @property
    def native_value(self) -> Any:
        """The reading."""
        return self.entity_description.value(self.cooler)


class RackSensor(RackEntity, SensorEntity):
    """A reading of the rack."""

    entity_description: RackSensorDescription

    def __init__(self, coordinator: RackPilotCoordinator, description: RackSensorDescription) -> None:
        super().__init__(coordinator, description.key)
        self.entity_description = description

    @property
    def native_value(self) -> Any:
        """The reading."""
        return self.entity_description.value(self.status)


class HostSensor(RackEntity, SensorEntity):
    """The power state of a server, as RackPilot has verified it. Unreachable is not off."""

    _attr_device_class = SensorDeviceClass.ENUM
    _attr_options = HOST_STATES

    def __init__(self, coordinator: RackPilotCoordinator, host_id: str) -> None:
        super().__init__(coordinator, f"host_{host_id}")
        self.host_id = host_id
        self._attr_translation_key = "host"
        self._attr_translation_placeholders = {"name": coordinator.data.hosts[host_id]["name"]}

    @property
    def available(self) -> bool:
        """Whether the server is still in the routine."""
        return super().available and self.host_id in self.coordinator.data.hosts

    @property
    def native_value(self) -> str:
        """The state."""
        state = self.coordinator.data.hosts.get(self.host_id, {}).get("state")
        return state if state in HOST_STATES else "unknown"
