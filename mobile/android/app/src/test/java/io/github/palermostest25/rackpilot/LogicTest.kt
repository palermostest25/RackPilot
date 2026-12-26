package io.github.palermostest25.rackpilot

import io.github.palermostest25.rackpilot.ui.nextAt
import kotlinx.coroutines.runBlocking
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import okhttp3.tls.HandshakeCertificates
import okhttp3.tls.HeldCertificate
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import java.time.Duration
import java.time.Instant
import java.time.LocalTime
import java.time.ZoneId

class LogicTest {
    private val perth = ZoneId.of("Australia/Perth")

    @Test
    fun parsesPairingLinks() {
        val pin = "a".repeat(64)
        val l = PairLink.parse("rackpilot://pair?c=ABCD-EFGH&p=$pin&u=https%3A%2F%2F192.0.2.10%3A8787")!!
        assertEquals("https://192.0.2.10:8787", l.url)
        assertEquals("ABCD-EFGH", l.code)
        assertEquals(pin, l.pin)
        assertNull(PairLink.parse("https://example.invalid/pair?u=x&c=y"))
        assertNull(PairLink.parse("rackpilot://pair?u=javascript%3Aalert(1)&c=y"))
        assertNull(PairLink.parse("rackpilot://pair?u=https%3A%2F%2Fa&c=y&p=short")?.pin)
    }

    @Test
    fun routingAndReminderLifetime() {
        val now = Instant.parse("2026-12-19T13:00:00Z")
        val s = status("""{"alerts":{"shutdown":false,"failure":false},"routine":{"next":{"key":"k","at":"2026-12-19T13:05:00Z"}}}""")
        val job = JobInfo(id = "j", kind = "shutdown", state = "completed")
        assertTrue(status("{}").alerts.allows(job))
        assertTrue(!s.alerts.allows(job))
        assertTrue(s.alerts.allows(job.copy(kind = "startup")))
        assertTrue(!s.alerts.allows(job.copy(state = "blocked")))
        assertTrue(AlertRoutes().allows(job.copy(state = "blocked")))
        assertTrue(!AlertRoutes().allows(job.copy(dryRun = true)))
        assertEquals(s, status(json.encodeToString(Status.serializer(), s)))
        assertEquals("k@" + now.plusSeconds(300).epochSecond, s.reminder(10, now)?.tag)
        assertNull(s.reminder(0, now))
        assertNull(s.reminder(10, now.plusSeconds(300)))
        assertNull(s.copy(alerts = AlertRoutes(warning = false)).reminder(10, now))
        assertNull(PairLink.parse("rackpilot://pair?u=https://example.invalid&c=ABCD-EFGH&p=short"))
        assertTrue(!PairLink.validAddress("https://example.invalid/?query"))
        assertTrue(!PairLink.validAddress("https://user@example.invalid"))
        assertTrue(!PairLink.validAddress("https://example.invalid:99999"))
    }

    private fun status(body: String) = json.decodeFromString<Status>(body)

    @Test
    fun heroFollowsTheNight() {
        val base = """"timezone":"Australia/Perth","armed":true,"routine":{"id":"n","name":"Night","armed":true,"days":[false,true,true,true,true,true,false],"next":{"key":"sched:n:2026-12-19:shutdown","at":"2026-12-19T21:30:00+08:00","planned":"2026-12-19T23:00:00+08:00","wake_key":"sched:n:2026-12-19:startup","wake_at":"2026-12-20T05:30:00+08:00","wake_planned":"2026-12-20T06:00:00+08:00"}}"""
        val now = Instant.parse("2026-12-19T12:00:00Z")
        val decoded = status("{$base}")
        assertEquals("Weekdays", decoded.routine.daysSummary())
        val h = decoded.hero(now) as Hero.Scheduled
        assertTrue(h.early && !h.delayed && !h.warning && !h.dryRun && h.wakeEarly && h.wakeMoved)
        assertEquals("21:30", h.at.clock(perth))
        assertEquals("sched:n:2026-12-19:startup", h.wakeKey)
        assertEquals("05:30", h.wake?.clock(perth))
        val warn = status("""{$base,"job":{"id":"j","key":"sched:n:2026-12-19:shutdown","kind":"shutdown","state":"pending","not_before":"2026-12-19T21:30:00.123456789+08:00"}}""").hero(now)
        assertTrue((warn as Hero.Scheduled).warning)
        assertTrue(status("""{$base,"job":{"id":"j","kind":"shutdown","state":"running","total":4,"done":1}}""").hero(now) is Hero.ShuttingDown)
        val asleep = status("""{$base,"asleep":{"since":"2026-12-19T23:05:00+08:00","wake_key":"sched:n:2026-12-19:startup","wake_at":"2026-12-20T05:00:00+08:00","wake_planned":"2026-12-20T06:00:00+08:00"}}""").hero(now) as Hero.Asleep
        assertTrue(asleep.wakeEarly && asleep.wakeMoved)
        assertEquals("sched:n:2026-12-19:startup", asleep.wakeKey)
        assertTrue(status("""{"routine":{}}""").hero(now) is Hero.NoRoutine)
        val unarmed = status("{" + base.replace("\"armed\":true,\"routine\"", "\"armed\":false,\"routine\"") + "}").hero(now) as Hero.Scheduled
        assertTrue(unarmed.dryRun)
        val withOutage = status("""{$base,"outage":{"id":"d1","name":"Rack UPS","armed":true,"grace_min":5,"min_charge_pct":60,"min_runtime_min":15,"max_outage_min":10,"cancel_if_mains_returns":true,"recovery_mode":"previous","recovery_stable_min":5,"min_recharge_pct":50},"climate":[{"id":"coolzy","name":"Coolzy","model":"P110M","on":true,"mode":"on","reachable":true,"can_control":true,"can_run_timer":true,"can_configure":true,"run_until":"2026-12-20T08:00:00Z","power_w":212.4,"today_wh":850,"month_wh":12000,"temperature_c":32.4,"on_above_c":32,"off_at_or_below_c":30,"min_on_sec":14400,"auto_armed":true,"automation_armed":true,"reason":"Timed run","health":"ok","health_reason":""}]}""")
        assertEquals("Below 60% or 15 min · auto-starts at 50%", withOutage.outage?.summary())
        assertEquals("coolzy", withOutage.climate.firstOrNull()?.id)
        assertEquals(212.4, withOutage.climate.firstOrNull()?.powerW)
        assertEquals(true, withOutage.climate.firstOrNull()?.canRunTimer)
        assertEquals(true, withOutage.climate.firstOrNull()?.canConfigure)
        assertEquals("2026-12-20T08:00:00Z", withOutage.climate.firstOrNull()?.runUntil)
    }

    @Test
    fun timesAndDurations() {
        val now = Instant.parse("2026-12-19T13:00:00Z") // 21:00 Perth
        assertEquals(Instant.parse("2026-12-19T13:30:00Z"), nextAt(LocalTime.of(21, 30), perth, now))
        assertEquals(Instant.parse("2026-12-19T17:00:00Z"), nextAt(LocalTime.of(1, 0), perth, now))
        assertEquals("1 h 52 min", Duration.ofMinutes(112).human())
        assertEquals("under a minute", Duration.ofSeconds(20).human())
        assertNull(instant("0001-01-01T00:00:00Z"))
        assertEquals("Tonight", Instant.parse("2026-12-19T16:06:00Z").day(perth, now)) // 00:06 after midnight
        assertEquals("Today", Instant.parse("2026-12-19T17:00:00Z").day(perth, Instant.parse("2026-12-19T16:30:00Z")))
        assertEquals("Tomorrow", Instant.parse("2026-12-19T22:00:00Z").day(perth, now))
        assertEquals("Today", Instant.parse("2026-12-19T02:00:00Z").day(perth, now))
    }

    @Test
    fun talksToTheApi() = runBlocking {
        MockWebServer().use { server ->
            server.enqueue(MockResponse.Builder().body("""{"token":"rpm_x","id":"phone_1","name":"Pixel"}""").build())
            server.enqueue(MockResponse.Builder().body("""{"climate":[{"id":"coolzy","name":"Coolzy","on":true,"mode":"on","run_until":"2026-12-20T08:00:00Z","reachable":true,"can_control":true,"can_run_timer":true,"can_configure":true}]}""").build())
            server.enqueue(MockResponse.Builder().body("""{"climate":[{"id":"coolzy","name":"Coolzy","on":false,"on_above_c":31.5,"off_at_or_below_c":29.5,"min_on_sec":7200,"auto_armed":true,"reachable":true,"can_control":true,"can_run_timer":true,"can_configure":true}]}""").build())
            server.enqueue(MockResponse.Builder().code(401).body("""{"error":"This phone is no longer paired"}""").build())
            server.start()
            val base = server.url("/").toString().trimEnd('/')
            assertEquals("rpm_x", Api(base, null, null).pair("ABCD-EFGH", "Pixel"))
            val req = server.takeRequest()
            assertEquals("/api/v1/mobile/pair", req.url.encodedPath)
            assertTrue(req.body!!.utf8().contains("\"platform\":\"android\""))
            val clStatus = Api(base, "rpm_x", null).climate("coolzy", "on", runSec = 7200)
            assertEquals(true, clStatus.climate.first().on)
            val clReq = server.takeRequest()
            assertEquals("/api/v1/mobile/climate", clReq.url.encodedPath)
            val clBody = clReq.body!!.utf8()
            assertTrue(clBody.contains("\"command\":\"on\"") && clBody.contains("\"run_sec\":7200"))
            val ruleStatus = Api(base, "rpm_x", null).climateRule("coolzy", 31.5, 29.5, 7200, true)
            assertEquals(31.5, ruleStatus.climate.first().onAboveC, 0.001)
            val ruleReq = server.takeRequest()
            assertEquals("/api/v1/mobile/climate/rule", ruleReq.url.encodedPath)
            val ruleBody = ruleReq.body!!.utf8()
            assertTrue(ruleBody.contains("\"on_above_c\":31.5") && ruleBody.contains("\"auto_armed\":true"))
            try {
                Api(base, "rpm_x", null).status()
                fail("expected 401")
            } catch (e: ApiException) {
                assertTrue(e.unauthorized)
                assertEquals("This phone is no longer paired", e.message)
            }
            assertEquals("Bearer rpm_x", server.takeRequest().headers["Authorization"])
        }
    }

    @Test
    fun pinsTheControllerCertificate() = runBlocking {
        val cert = HeldCertificate.Builder().addSubjectAlternativeName("192.0.2.1").build()
        val tls = HandshakeCertificates.Builder().heldCertificate(cert).build()
        MockWebServer().use { server ->
            server.useHttps(tls.sslSocketFactory())
            repeat(2) { server.enqueue(MockResponse.Builder().body("""{"routine":{}}""").build()) }
            server.start()
            val base = server.url("/").toString().trimEnd('/')
            val pin = sha256(cert.certificate.encoded)
            // Self-signed, wrong host name: accepted only through the pin.
            assertTrue(Api(base, "rpm_x", pin).status().hero() is Hero.NoRoutine)
            assertEquals(pin, Api.presentedPin(base))
            try {
                Api(base, "rpm_x", "0".repeat(64)).status()
                fail("wrong pin accepted")
            } catch (e: ApiException) {
                assertTrue(e.message!!.contains("certificate"))
            }
            try {
                Api(base, "rpm_x", null).status()
                fail("untrusted certificate accepted without a pin")
            } catch (_: ApiException) {
            }
        }
    }
}
