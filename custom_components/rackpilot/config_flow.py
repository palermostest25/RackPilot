"""Connects Home Assistant to RackPilot."""

from __future__ import annotations

from collections.abc import Mapping
from typing import Any

import voluptuous as vol

from homeassistant.config_entries import SOURCE_REAUTH, SOURCE_USER, ConfigFlow, ConfigFlowResult
from homeassistant.const import CONF_TOKEN, CONF_URL
from homeassistant.helpers.aiohttp_client import async_get_clientsession
from homeassistant.helpers.selector import TextSelector, TextSelectorConfig, TextSelectorType

from .api import (
    CannotConnect,
    CertificateProblem,
    InvalidAuth,
    RackPilotClient,
    RackPilotError,
    fetch_fingerprint,
    normalize_url,
)
from .const import CONF_FINGERPRINT, DOMAIN

SCHEMA = vol.Schema(
    {
        vol.Required(CONF_URL): TextSelector(TextSelectorConfig(type=TextSelectorType.URL)),
        vol.Required(CONF_TOKEN): TextSelector(TextSelectorConfig(type=TextSelectorType.PASSWORD)),
    }
)


class RackPilotConfigFlow(ConfigFlow, domain=DOMAIN):
    """Address and token, and the certificate when it is RackPilot's own."""

    VERSION = 1

    def __init__(self) -> None:
        self._data: dict[str, Any] = {}

    async def async_step_user(self, user_input: dict[str, Any] | None = None) -> ConfigFlowResult:
        """Ask for the address and the token."""
        errors: dict[str, str] = {}
        if user_input is not None:
            try:
                url = normalize_url(user_input[CONF_URL])
            except ValueError:
                errors[CONF_URL] = "invalid_url"
            else:
                if self.source == SOURCE_USER:
                    self._async_abort_entries_match({CONF_URL: url})
                self._data = {CONF_URL: url, CONF_TOKEN: user_input[CONF_TOKEN].strip()}
                try:
                    return await self._async_try()
                except CertificateProblem:
                    return await self.async_step_certificate()
                except InvalidAuth:
                    errors[CONF_TOKEN] = "invalid_auth"
                except CannotConnect:
                    errors["base"] = "cannot_connect"
                except RackPilotError:
                    errors["base"] = "unknown_answer"
        shown = user_input or self._data
        return self.async_show_form(
            step_id="user",
            data_schema=self.add_suggested_values_to_schema(SCHEMA, {CONF_URL: shown.get(CONF_URL)}),
            errors=errors,
        )

    async def async_step_certificate(self, user_input: dict[str, Any] | None = None) -> ConfigFlowResult:
        """Show the certificate that RackPilot made for itself; accept that one only."""
        errors: dict[str, str] = {}
        if user_input is not None:
            try:
                return await self._async_try()
            except InvalidAuth:
                self._data.pop(CONF_FINGERPRINT, None)
                return self.async_show_form(
                    step_id="user",
                    data_schema=self.add_suggested_values_to_schema(SCHEMA, {CONF_URL: self._data[CONF_URL]}),
                    errors={CONF_TOKEN: "invalid_auth"},
                )
            except CertificateProblem:
                self._data.pop(CONF_FINGERPRINT, None)
                errors["base"] = "certificate_changed"
            except RackPilotError:
                errors["base"] = "cannot_connect"
        if CONF_FINGERPRINT not in self._data:
            try:
                self._data[CONF_FINGERPRINT] = await fetch_fingerprint(self._data[CONF_URL])
            except CannotConnect:
                return self.async_abort(reason="cannot_connect")
        pin = self._data[CONF_FINGERPRINT].upper()
        return self.async_show_form(
            step_id="certificate",
            errors=errors,
            description_placeholders={
                "url": self._data[CONF_URL],
                "fingerprint": ":".join(pin[i : i + 2] for i in range(0, len(pin), 2)),
            },
        )

    async def async_step_reauth(self, entry_data: Mapping[str, Any]) -> ConfigFlowResult:
        """The token was revoked, or the certificate changed."""
        self._data = {CONF_URL: entry_data[CONF_URL]}
        return await self.async_step_user()

    async def async_step_reconfigure(self, user_input: dict[str, Any] | None = None) -> ConfigFlowResult:
        """RackPilot moved, or gets another token."""
        self._data = {CONF_URL: self._get_reconfigure_entry().data[CONF_URL]}
        return await self.async_step_user()

    async def _async_try(self) -> ConfigFlowResult:
        client = RackPilotClient(
            async_get_clientsession(self.hass), self._data[CONF_URL], self._data[CONF_TOKEN], self._data.get(CONF_FINGERPRINT)
        )
        await client.climate()
        if self.source == SOURCE_USER:
            return self.async_create_entry(title="RackPilot", data=self._data)
        entry = self._get_reauth_entry() if self.source == SOURCE_REAUTH else self._get_reconfigure_entry()
        return self.async_update_reload_and_abort(entry, data=self._data)
