package io.github.palermostest25.rackpilot

import android.app.Application
import android.os.Build
import android.provider.Settings
import androidx.lifecycle.AndroidViewModel
import androidx.lifecycle.viewModelScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import java.time.Instant

data class UiState(
    val paired: Boolean = false,
    val status: Status? = null,
    val updated: Instant? = null,
    val loading: Boolean = false,
    val busy: String? = null,
    val error: String? = null,
    val message: String? = null,
    val url: String = "",
    val pinned: Boolean = false,
)

/** A pairing that still needs the owner to confirm the certificate (manual entry). */
data class TrustPrompt(val link: PairLink, val fingerprint: String)

class Model(app: Application) : AndroidViewModel(app) {
    private val store = Store(app)
    private val _ui = MutableStateFlow(fromStore())
    val ui: StateFlow<UiState> = _ui.asStateFlow()
    val trust = MutableStateFlow<TrustPrompt?>(null)
    var lead: Int
        get() = store.leadMinutes
        set(v) {
            store.leadMinutes = v
            store.lastStatus?.let { Alerts.schedule(getApplication(), it, store) }
        }
    private var poller: Job? = null

    private fun fromStore(): UiState {
        val p = store.pairing
        return UiState(paired = p != null, status = store.lastStatus, url = p?.url ?: "", pinned = p?.pin != null)
    }

    /** Refresh every 15 seconds while the app is on screen. */
    fun foreground(on: Boolean) {
        poller?.cancel()
        if (!on) return
        poller = viewModelScope.launch {
            while (isActive) {
                refresh(quiet = true)
                delay(15_000)
            }
        }
    }

    fun refresh(quiet: Boolean = false) {
        if (store.pairing == null) {
            if (_ui.value.paired) _ui.value = UiState(error = "Pair this phone again.")
            return
        }
        viewModelScope.launch {
            if (!quiet) _ui.update { it.copy(loading = true) }
            val s = Alerts.sync(getApplication())
            if (store.pairing == null) {
                _ui.value = UiState(error = "This phone was unpaired in RackPilot. Pair it again.")
                return@launch
            }
            _ui.update {
                if (s != null) it.copy(status = s, updated = Instant.now(), loading = false, error = null)
                else it.copy(loading = false, error = "Can't reach RackPilot. Are you on your home network?")
            }
        }
    }

    fun act(label: String, action: String, key: String, at: Instant? = null, minutes: Int? = null, done: String) {
        if (_ui.value.busy != null) return
        val p = store.pairing ?: return
        viewModelScope.launch {
            _ui.update { it.copy(busy = label) }
            try {
                val s = Alerts.requests.withLock {
                    if (store.pairing != p) return@launch
                    val response = p.api().routine(action, key, at, minutes)
                    if (store.pairing != p) return@launch
                    store.lastStatus = response
                    Alerts.schedule(getApplication(), response, store, key)
                    response
                }
                _ui.update { it.copy(status = s, updated = Instant.now(), busy = null, error = null, message = done) }
            } catch (e: ApiException) {
                if (store.pairing != p) return@launch
                if (e.unauthorized) {
                    store.pairing = null
                    Alerts.stopAll(getApplication())
                    _ui.value = UiState(error = e.message)
                } else _ui.update { it.copy(busy = null, message = e.message) }
            }
        }
    }

    fun saveSchedule(shutdownAt: String, startAt: String, startEnabled: Boolean, days: List<Boolean>, warningMin: Int, onSuccess: () -> Unit) {
        if (_ui.value.busy != null) return
        val p = store.pairing ?: return
        viewModelScope.launch {
            _ui.update { it.copy(busy = "schedule") }
            try {
                val s = Alerts.requests.withLock {
                    if (store.pairing != p) return@launch
                    val response = p.api().schedule(shutdownAt, startAt, startEnabled, days, warningMin)
                    if (store.pairing != p) return@launch
                    store.lastStatus = response
                    Alerts.schedule(getApplication(), response, store)
                    response
                }
                _ui.update { it.copy(status = s, updated = Instant.now(), busy = null, error = null, message = "Schedule saved") }
                onSuccess()
            } catch (e: ApiException) {
                if (store.pairing != p) return@launch
                if (e.unauthorized) {
                    store.pairing = null
                    Alerts.stopAll(getApplication())
                    _ui.value = UiState(error = e.message)
                } else _ui.update { it.copy(busy = null, message = e.message) }
            }
        }
    }

    fun saveOutage(cfg: OutageConfig, onSuccess: () -> Unit) {
        if (_ui.value.busy != null) return
        val p = store.pairing ?: return
        viewModelScope.launch {
            _ui.update { it.copy(busy = "outage") }
            try {
                val s = Alerts.requests.withLock {
                    if (store.pairing != p) return@launch
                    val response = p.api().outage(cfg)
                    if (store.pairing != p) return@launch
                    store.lastStatus = response
                    response
                }
                _ui.update { it.copy(status = s, updated = Instant.now(), busy = null, error = null, message = "Power outage settings saved") }
                onSuccess()
            } catch (e: ApiException) {
                if (store.pairing != p) return@launch
                if (e.unauthorized) {
                    store.pairing = null
                    Alerts.stopAll(getApplication())
                    _ui.value = UiState(error = e.message)
                } else _ui.update { it.copy(busy = null, message = e.message) }
            }
        }
    }

    fun climateCommand(id: String, name: String, command: String, runSec: Int? = null) {
        if (_ui.value.busy != null) return
        val p = store.pairing ?: return
        val done = when {
            runSec != null && runSec > 0 -> "$name running for ${runSec / 3600} h"
            command == "on" -> "$name turned on"
            command == "off" -> "$name turned off"
            else -> "$name set to auto"
        }
        viewModelScope.launch {
            _ui.update { it.copy(busy = "climate:$id:$command") }
            try {
                val s = Alerts.requests.withLock {
                    if (store.pairing != p) return@launch
                    val response = p.api().climate(id, command, runSec)
                    if (store.pairing != p) return@launch
                    store.lastStatus = response
                    response
                }
                _ui.update { it.copy(status = s, updated = Instant.now(), busy = null, error = null, message = done) }
            } catch (e: ApiException) {
                if (store.pairing != p) return@launch
                if (e.unauthorized) {
                    store.pairing = null
                    Alerts.stopAll(getApplication())
                    _ui.value = UiState(error = e.message)
                } else _ui.update { it.copy(busy = null, message = e.message) }
            }
        }
    }

    fun saveClimateRule(id: String, name: String, onAboveC: Double, offAtOrBelowC: Double, minOnSec: Int, autoArmed: Boolean, onSuccess: () -> Unit) {
        if (_ui.value.busy != null) return
        val p = store.pairing ?: return
        viewModelScope.launch {
            _ui.update { it.copy(busy = "climate-rule:$id") }
            try {
                val s = Alerts.requests.withLock {
                    if (store.pairing != p) return@launch
                    val response = p.api().climateRule(id, onAboveC, offAtOrBelowC, minOnSec, autoArmed)
                    if (store.pairing != p) return@launch
                    store.lastStatus = response
                    response
                }
                _ui.update { it.copy(status = s, updated = Instant.now(), busy = null, error = null, message = "$name rule saved") }
                onSuccess()
            } catch (e: ApiException) {
                if (store.pairing != p) return@launch
                if (e.unauthorized) {
                    store.pairing = null
                    Alerts.stopAll(getApplication())
                    _ui.value = UiState(error = e.message)
                } else _ui.update { it.copy(busy = null, message = e.message) }
            }
        }
    }

    fun consumeMessage() = _ui.update { it.copy(message = null) }

    fun pair(link: PairLink, trusted: Boolean = false) {
        if (_ui.value.paired || _ui.value.busy != null) return
        viewModelScope.launch {
            _ui.update { it.copy(busy = "pair", error = null) }
            var pin = link.pin
            // Typed by hand: show the certificate so the owner can compare it.
            if (pin == null && link.url.startsWith("https://") && !trusted) {
                val presented = runCatching { Api.presentedPin(link.url) }.getOrNull()
                if (presented != null && !Api.systemTrusted(link.url)) {
                    trust.value = TrustPrompt(link, presented)
                    _ui.update { it.copy(busy = null) }
                    return@launch
                }
            }
            if (trusted) pin = trust.value?.fingerprint
            trust.value = null
            try {
                val name = Settings.Global.getString(getApplication<Application>().contentResolver, "device_name") ?: Build.MODEL
                val token = Api(link.url, null, pin).pair(link.code, name)
                store.pairing = Pairing(link.url, token, pin)
                store.lastResult = ""
                Alerts.startBackground(getApplication())
                _ui.value = fromStore().copy(message = "Paired with RackPilot")
                refresh()
            } catch (e: ApiException) {
                _ui.update { it.copy(busy = null, error = e.message) }
            }
        }
    }

    fun unpair() {
        val p = store.pairing
        viewModelScope.launch {
            store.pairing = null
            Alerts.stopAll(getApplication())
            _ui.value = UiState()
            p?.api()?.unpair()
        }
    }
}
