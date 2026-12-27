package io.github.palermostest25.rackpilot

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.put
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import java.net.URI
import java.security.MessageDigest
import java.security.cert.CertificateException
import java.security.cert.X509Certificate
import java.time.Instant
import java.time.OffsetDateTime
import java.util.concurrent.TimeUnit
import javax.net.ssl.SSLContext
import javax.net.ssl.TrustManagerFactory
import javax.net.ssl.X509TrustManager
import java.security.KeyStore

val json = Json {
    ignoreUnknownKeys = true
    explicitNulls = false
    coerceInputValues = true
}

/** Parses a Go time (RFC 3339, optional nanoseconds). The zero time is null. */
fun instant(s: String?): Instant? {
    if (s.isNullOrBlank() || s.startsWith("0001-")) return null
    return runCatching { OffsetDateTime.parse(s).toInstant() }.getOrNull()
}

@Serializable
data class Occurrence(
    val key: String,
    val at: String,
    val planned: String? = null,
    @SerialName("wake_key") val wakeKey: String? = null,
    @SerialName("wake_at") val wakeAt: String? = null,
    @SerialName("wake_planned") val wakePlanned: String? = null,
)

@Serializable
data class Routine(
    val id: String = "",
    val name: String = "",
    val armed: Boolean = false,
    @SerialName("shutdown_at") val shutdownAt: String = "",
    @SerialName("start_at") val startAt: String = "",
    @SerialName("start_enabled") val startEnabled: Boolean = false,
    @SerialName("warning_min") val warningMin: Int = 0,
    val days: List<Boolean> = emptyList(),
    val next: Occurrence? = null,
    val skipped: List<Occurrence> = emptyList(),
) {
    fun activeDays(): List<Boolean> = if (days.size == 7) days else List(7) { true }

    fun daysSummary(): String {
        val d = activeDays()
        if (d.all { it }) return "Every day"
        if (!d[0] && d[1] && d[2] && d[3] && d[4] && d[5] && !d[6]) return "Weekdays"
        if (d[0] && !d[1] && !d[2] && !d[3] && !d[4] && !d[5] && d[6]) return "Weekends"
        val order = listOf(1 to "Mon", 2 to "Tue", 3 to "Wed", 4 to "Thu", 5 to "Fri", 6 to "Sat", 0 to "Sun")
        val names = order.mapNotNull { (idx, name) -> if (d[idx]) name else null }
        return names.joinToString(", ").ifEmpty { "No days" }
    }
}

@Serializable
data class JobInfo(
    val id: String,
    val key: String = "",
    val kind: String,
    val state: String,
    @SerialName("dry_run") val dryRun: Boolean = false,
    @SerialName("not_before") val notBefore: String = "",
    @SerialName("finished_at") val finishedAt: String = "",
    val total: Int = 0,
    val done: Int = 0,
    val failed: Int = 0,
    val summary: String = "",
    val dismissible: Boolean = false,
)

@Serializable
data class Asleep(
    val since: String = "",
    @SerialName("wake_key") val wakeKey: String? = null,
    @SerialName("wake_at") val wakeAt: String? = null,
    @SerialName("wake_planned") val wakePlanned: String? = null,
)

@Serializable
data class Host(val id: String, val name: String, val state: String)

@Serializable
data class Guests(val running: Int = 0, val total: Int = 0)

@Serializable
data class Ups(
    val name: String = "",
    val stale: Boolean = false,
    val online: Boolean = false,
    @SerialName("on_battery") val onBattery: Boolean = false,
    @SerialName("low_battery") val lowBattery: Boolean = false,
    val charge: Double? = null,
    @SerialName("runtime_s") val runtimeS: Double? = null,
    @SerialName("load_pct") val loadPct: Double? = null,
    @SerialName("load_w") val loadW: Double? = null,
)

@Serializable
data class OutageConfig(
    val id: String = "",
    val name: String = "",
    val armed: Boolean = false,
    @SerialName("grace_min") val graceMin: Int = 5,
    @SerialName("min_charge_pct") val minChargePct: Int = 60,
    @SerialName("min_runtime_min") val minRuntimeMin: Int = 15,
    @SerialName("max_outage_min") val maxOutageMin: Int = 10,
    @SerialName("cancel_if_mains_returns") val cancelIfMainsReturns: Boolean = true,
    @SerialName("recovery_mode") val recoveryMode: String = "previous",
    @SerialName("recovery_stable_min") val recoveryStableMin: Int = 5,
    @SerialName("min_recharge_pct") val minRechargePct: Int = 50,
) {
    fun summary(): String {
        val down = "Below $minChargePct% or $minRuntimeMin min"
        val up = if (recoveryMode == "remain_off") "stays off" else "auto-starts at $minRechargePct%"
        return "$down · $up"
    }
}

@Serializable
data class AlertRoutes(
    val warning: Boolean = true,
    val shutdown: Boolean = true,
    val startup: Boolean = true,
    val failure: Boolean = true,
) {
    fun allows(job: JobInfo): Boolean = !job.dryRun && when (job.state) {
        "blocked", "failed", "aborted" -> failure
        "completed" -> (job.kind == "shutdown" && shutdown) || (job.kind == "startup" && startup)
        else -> false
    }

    fun description() = buildList {
        if (warning) add("shutdown warnings")
        if (shutdown) add("shutdown results")
        if (startup) add("startup results")
        if (failure) add("failures and blocked jobs")
    }.joinToString().ifEmpty { "none" }
}

@Serializable
data class ClimateDevice(
    val id: String,
    val name: String,
    val model: String = "",
    val on: Boolean? = null,
    val mode: String = "auto",
    val reachable: Boolean = false,
    @SerialName("can_control") val canControl: Boolean = false,
    @SerialName("power_w") val powerW: Double? = null,
    @SerialName("today_wh") val todayWh: Double? = null,
    @SerialName("month_wh") val monthWh: Double? = null,
    @SerialName("temperature_c") val temperatureC: Double? = null,
    @SerialName("temperature_at") val temperatureAt: String? = null,
    @SerialName("on_above_c") val onAboveC: Double = 32.0,
    @SerialName("off_at_or_below_c") val offAtOrBelowC: Double = 30.0,
    @SerialName("min_on_sec") val minOnSec: Int = 14400,
    @SerialName("on_since") val onSince: String? = null,
    @SerialName("min_on_until") val minOnUntil: String? = null,
    @SerialName("run_until") val runUntil: String? = null,
    @SerialName("auto_paused_until") val autoPausedUntil: String? = null,
    @SerialName("min_off_until") val minOffUntil: String? = null,
    val reason: String = "",
    val health: String = "ok",
    @SerialName("health_reason") val healthReason: String = "",
    @SerialName("sampled_at") val sampledAt: String? = null,
    @SerialName("can_run_timer") val canRunTimer: Boolean = false,
    @SerialName("can_configure") val canConfigure: Boolean = false,
    @SerialName("auto_armed") val autoArmed: Boolean = false,
    @SerialName("automation_armed") val automationArmed: Boolean = false,
    @SerialName("temperature_stale") val temperatureStale: Boolean = false,
)

@Serializable
data class Status(
    val alerts: AlertRoutes = AlertRoutes(),
    @SerialName("server_time") val serverTime: String = "",
    val timezone: String = "UTC",
    val version: String = "",
    val armed: Boolean = false,
    @SerialName("max_delay_min") val maxDelayMin: Int = 0,
    val routine: Routine = Routine(),
    val job: JobInfo? = null,
    val last: JobInfo? = null,
    val asleep: Asleep? = null,
    val hosts: List<Host> = emptyList(),
    val guests: Guests = Guests(),
    val ups: Ups? = null,
    val outage: OutageConfig? = null,
    val climate: List<ClimateDevice> = emptyList(),
)

@Serializable
private data class PairReply(val token: String, val id: String, val name: String)

class ApiException(message: String, val unauthorized: Boolean = false) : Exception(message)

/** Pairing details from the QR code or typed by hand. */
data class PairLink(val url: String, val code: String, val pin: String?) {
    companion object {
        fun validAddress(url: String): Boolean = runCatching {
            val u = URI(url)
            u.scheme in listOf("https", "http") && !u.host.isNullOrBlank() &&
                u.rawUserInfo == null && u.rawQuery == null && u.rawFragment == null &&
                (u.port == -1 || u.port in 1..65535) && !u.rawAuthority.endsWith(":")
        }.getOrDefault(false)

        /** rackpilot://pair?u=<server>&c=<code>&p=<sha256 of the TLS certificate> */
        fun parse(text: String): PairLink? = runCatching {
            val uri = URI(text.trim())
            if (uri.scheme != "rackpilot" || uri.host != "pair") return null
            val q = uri.rawQuery.split("&").associate {
                val (k, v) = it.split("=", limit = 2) + listOf("")
                k to java.net.URLDecoder.decode(v, "UTF-8")
            }
            val url = q["u"]?.trimEnd('/') ?: return null
            val code = q["c"] ?: return null
            if (!validAddress(url) || !code.matches(Regex("[A-Za-z2-9]{4}-?[A-Za-z2-9]{4}"))) return null
            val pin = q["p"]?.lowercase()
            if (pin != null && (!url.startsWith("https://") || !pin.matches(Regex("[0-9a-f]{64}")))) return null
            PairLink(url, code, pin)
        }.getOrNull()
    }
}

/**
 * Talks to one controller. With a pin, the server's leaf certificate must
 * match that SHA-256 exactly (self-signed controllers); without one, the
 * system trust store decides.
 */
class Api(private val base: String, private val token: String?, pin: String?) {
    companion object {
        private fun hostPort(url: String): Pair<String, Int> {
            val u = URI(url)
            return u.host to (if (u.port > 0) u.port else 443)
        }

        /** SHA-256 of the certificate a controller presents. Sends no data. */
        suspend fun presentedPin(url: String): String = withContext(Dispatchers.IO) {
            var leaf: X509Certificate? = null
            val capture = object : X509TrustManager {
                override fun checkServerTrusted(chain: Array<out X509Certificate>, authType: String) {
                    leaf = chain.firstOrNull()
                }
                override fun checkClientTrusted(chain: Array<out X509Certificate>, authType: String) {}
                override fun getAcceptedIssuers(): Array<X509Certificate> = emptyArray()
            }
            val ctx = SSLContext.getInstance("TLS").apply { init(null, arrayOf(capture), null) }
            val (host, port) = hostPort(url)
            (ctx.socketFactory.createSocket() as javax.net.ssl.SSLSocket).use { s ->
                s.connect(java.net.InetSocketAddress(host, port), 8000)
                s.soTimeout = 8000
                s.startHandshake()
            }
            sha256(leaf?.encoded ?: throw ApiException("The controller sent no certificate"))
        }

        /** Whether the system trust store accepts the controller (a real certificate). */
        suspend fun systemTrusted(url: String): Boolean = withContext(Dispatchers.IO) {
            runCatching {
                val (host, port) = hostPort(url)
                (javax.net.ssl.SSLSocketFactory.getDefault().createSocket() as javax.net.ssl.SSLSocket).use { s ->
                    s.connect(java.net.InetSocketAddress(host, port), 8000)
                    s.soTimeout = 8000
                    s.sslParameters = s.sslParameters.apply { endpointIdentificationAlgorithm = "HTTPS" }
                    s.startHandshake()
                }
            }.isSuccess
        }
    }

    private val client: OkHttpClient = OkHttpClient.Builder()
        .followRedirects(false)
        .retryOnConnectionFailure(false)
        .connectTimeout(8, TimeUnit.SECONDS)
        .readTimeout(20, TimeUnit.SECONDS)
        .callTimeout(30, TimeUnit.SECONDS)
        .apply {
            if (pin != null) {
                val tm = PinnedTrust(pin)
                val ctx = SSLContext.getInstance("TLS").apply { init(null, arrayOf(tm), null) }
                sslSocketFactory(ctx.socketFactory, tm)
                // The pin names the exact certificate, so the host name in it
                // (often missing for an IP address) does not matter.
                hostnameVerifier { _, _ -> true }
            }
        }
        .build()

    private inline fun <reified T> decode(text: String): T = try {
        json.decodeFromString<T>(text)
    } catch (_: IllegalArgumentException) {
        throw ApiException("Unexpected answer from RackPilot")
    }

    suspend fun pair(code: String, name: String): String {
        val body = buildJsonObject {
            put("code", code)
            put("name", name)
            put("platform", "android")
        }
        val reply = call("POST", "pair", body)
        return decode<PairReply>(reply).token.takeIf { it.isNotBlank() } ?: throw ApiException("Missing pairing token")
    }

    suspend fun status(): Status = decode(call("GET", "status", null))

    suspend fun routine(action: String, key: String, at: Instant? = null, minutes: Int? = null): Status {
        val body = buildJsonObject {
            put("action", action)
            put("key", key)
            if (at != null) put("at", at.toString())
            if (minutes != null) put("minutes", minutes)
        }
        return decode(call("POST", "routine", body))
    }

    suspend fun schedule(shutdownAt: String, startAt: String, startEnabled: Boolean, days: List<Boolean>, warningMin: Int): Status {
        val body = buildJsonObject {
            put("shutdown_at", shutdownAt)
            put("start_at", startAt)
            put("start_enabled", startEnabled)
            put("days", JsonArray(days.map { JsonPrimitive(it) }))
            put("warning_min", warningMin)
        }
        return decode(call("POST", "schedule", body))
    }

    suspend fun outage(cfg: OutageConfig): Status {
        val body = buildJsonObject {
            put("grace_min", cfg.graceMin)
            put("min_charge_pct", cfg.minChargePct)
            put("min_runtime_min", cfg.minRuntimeMin)
            put("cancel_if_mains_returns", cfg.cancelIfMainsReturns)
            put("recovery_mode", cfg.recoveryMode)
            put("recovery_stable_min", cfg.recoveryStableMin)
            put("min_recharge_pct", cfg.minRechargePct)
        }
        return decode(call("POST", "outage", body))
    }

    suspend fun climate(id: String, command: String, runSec: Int? = null): Status {
        val body = buildJsonObject {
            put("id", id)
            put("command", command)
            if (runSec != null && runSec > 0) put("run_sec", runSec)
        }
        return decode(call("POST", "climate", body))
    }

    suspend fun climateRule(id: String, onAboveC: Double, offAtOrBelowC: Double, minOnSec: Int, autoArmed: Boolean): Status {
        val body = buildJsonObject {
            put("id", id)
            put("on_above_c", onAboveC)
            put("off_at_or_below_c", offAtOrBelowC)
            put("min_on_sec", minOnSec)
            put("auto_armed", autoArmed)
        }
        return decode(call("POST", "climate/rule", body))
    }

    suspend fun unpair() {
        try {
            call("POST", "unpair", JsonObject(emptyMap()))
        } catch (_: ApiException) {
            // Already unpaired or offline: forget the pairing either way.
        }
    }

    private suspend fun call(method: String, path: String, body: JsonObject?): String = withContext(Dispatchers.IO) {
        val req = Request.Builder().url("$base/api/v1/mobile/$path")
            .header("Accept", "application/json")
            .apply { if (token != null) header("Authorization", "Bearer $token") }
            .method(method, body?.toString()?.toRequestBody("application/json".toMediaType()))
            .build()
        val res = try {
            client.newCall(req).execute()
        } catch (e: java.io.IOException) {
            val tls = generateSequence(e as Throwable) { it.cause }.any { it is CertificateException || it is javax.net.ssl.SSLException } ||
                e.suppressed.any { it is javax.net.ssl.SSLException }
            throw ApiException(
                if (tls) "The controller's certificate does not match this pairing. Pair again from RackPilot."
                else "Can't reach RackPilot. Are you on your home network?"
            )
        }
        res.use {
            val text = try {
                it.body.string()
            } catch (_: java.io.IOException) {
                throw ApiException("Incomplete response from RackPilot", unauthorized = it.code == 401)
            }
            if (!it.isSuccessful) {
                val msg = runCatching { json.parseToJsonElement(text).let { e -> (e as JsonObject)["error"]?.jsonPrimitive?.content } }.getOrNull()
                throw ApiException(msg ?: "RackPilot answered ${it.code}", unauthorized = it.code == 401)
            }
            text
        }
    }
}

class PinnedTrust(private val pin: String) : X509TrustManager {
    private val system: X509TrustManager = TrustManagerFactory.getInstance(TrustManagerFactory.getDefaultAlgorithm()).run {
        init(null as KeyStore?)
        trustManagers.filterIsInstance<X509TrustManager>().first()
    }

    override fun checkServerTrusted(chain: Array<out X509Certificate>, authType: String) {
        val leaf = chain.firstOrNull() ?: throw CertificateException("no certificate")
        if (!sha256(leaf.encoded).equals(pin, ignoreCase = true)) throw CertificateException("certificate pin mismatch")
    }

    override fun checkClientTrusted(chain: Array<out X509Certificate>, authType: String) =
        system.checkClientTrusted(chain, authType)

    override fun getAcceptedIssuers(): Array<X509Certificate> = emptyArray()
}

fun sha256(bytes: ByteArray): String =
    MessageDigest.getInstance("SHA-256").digest(bytes).joinToString("") { "%02x".format(it) }
