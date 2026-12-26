"""The numbers of the cooler's rule."""

from __future__ import annotations

from dataclasses import dataclass

from homeassistant.components.number import NumberDeviceClass, NumberEntity, NumberEntityDescription, NumberMode
from homeassistant.const import EntityCategory, UnitOfTemperature, UnitOfTime
from homeassistant.core import HomeAssistant
from homeassistant.helpers.entity_platform import AddConfigEntryEntitiesCallback

from .coordinator import RackPilotConfigEntry, RackPilotCoordinator
from .entity import CoolerEntity, async_add_per_item


@dataclass(frozen=True, kw_only=True)
class RuleDescription(NumberEntityDescription):
    """A number of the rule, and how RackPilot stores it."""

    field: str
    factor: int = 1


RULE = (
    RuleDescription(
        key="on_above",
        field="on_above_c",
        device_class=NumberDeviceClass.TEMPERATURE,
        native_unit_of_measurement=UnitOfTemperature.CELSIUS,
        native_min_value=10,
        native_max_value=60,
        native_step=0.5,
    ),
    RuleDescription(
        key="off_at",
        field="off_at_or_below_c",
        device_class=NumberDeviceClass.TEMPERATURE,
        native_unit_of_measurement=UnitOfTemperature.CELSIUS,
        native_min_value=5,
        native_max_value=55,
        native_step=0.5,
    ),
    RuleDescription(
        key="minimum_run",
        field="min_on_sec",
        factor=3600,
        device_class=NumberDeviceClass.DURATION,
        native_unit_of_measurement=UnitOfTime.HOURS,
        native_min_value=0,
        native_max_value=24,
        native_step=0.5,
    ),
)


async def async_setup_entry(
    hass: HomeAssistant, entry: RackPilotConfigEntry, async_add_entities: AddConfigEntryEntitiesCallback
) -> None:
    """Set up the numbers."""
    c = entry.runtime_data
    async_add_per_item(
        entry,
        async_add_entities,
        lambda d: {k: v for k, v in d.coolers.items() if v.get("can_configure")},
        lambda i: [RuleNumber(c, i, x) for x in RULE],
    )


class RuleNumber(CoolerEntity, NumberEntity):
    """A number of the rule."""

    _attr_entity_category = EntityCategory.CONFIG
    _attr_mode = NumberMode.BOX
    entity_description: RuleDescription

    def __init__(self, coordinator: RackPilotCoordinator, cooler_id: str, description: RuleDescription) -> None:
        super().__init__(coordinator, cooler_id, description.key)
        self.entity_description = description

    @property
    def native_value(self) -> float | None:
        """The number."""
        value = self.cooler.get(self.entity_description.field)
        return None if value is None else value / self.entity_description.factor

    async def async_set_native_value(self, value: float) -> None:
        """Change the number."""
        d = self.entity_description
        await self.coordinator.async_rule(self.cooler_id, **{d.field: round(value * d.factor) if d.factor > 1 else value})
