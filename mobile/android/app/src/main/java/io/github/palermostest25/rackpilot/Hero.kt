package io.github.palermostest25.rackpilot

import java.time.Duration
import java.time.Instant
import java.time.ZoneId
import java.time.format.DateTimeFormatter

/** What the rack is doing, reduced to the one thing the home screen leads with. */
sealed interface Hero {
    /** Shutdown coming up. [warning] once the job exists (inside the warning time). */
    data class Scheduled(
        val key: String,
        val at: Instant,
        val planned: Instant?,
        val wake: Instant?,
        val warning: Boolean,
        val dryRun: Boolean,
        val wakeKey: String? = null,
        val wakePlanned: Instant? = null,
    ) : Hero {
        val early get() = planned != null && at.isBefore(planned.minusSeconds(30))
        val delayed get() = planned != null && at.isAfter(planned.plusSeconds(30))
        val wakeEarly get() = wake != null && wakePlanned != null && wake.isBefore(wakePlanned.minusSeconds(30))
        val wakeDelayed get() = wake != null && wakePlanned != null && wake.isAfter(wakePlanned.plusSeconds(30))
        val wakeMoved get() = wakeEarly || wakeDelayed
    }

    data class ShuttingDown(val done: Int, val total: Int, val dryRun: Boolean) : Hero
    data class WakingUp(val done: Int, val total: Int, val at: Instant?) : Hero
    data class Asleep(
        val since: Instant?,
        val wake: Instant?,
        val wakeKey: String? = null,
        val wakePlanned: Instant? = null,
    ) : Hero {
        val wakeEarly get() = wake != null && wakePlanned != null && wake.isBefore(wakePlanned.minusSeconds(30))
        val wakeDelayed get() = wake != null && wakePlanned != null && wake.isAfter(wakePlanned.plusSeconds(30))
        val wakeMoved get() = wakeEarly || wakeDelayed
    }
    data class NeedsAttention(val summary: String) : Hero
    data object NoRoutine : Hero
}

fun Status.hero(now: Instant = Instant.now()): Hero {
    val j = job
    if (j != null) {
        when {
            j.state == "blocked" -> return Hero.NeedsAttention(j.summary.ifBlank { "A step needs attention in RackPilot." })
            j.kind == "shutdown" && j.state == "running" -> return Hero.ShuttingDown(j.done, j.total, j.dryRun)
            j.kind == "startup" -> return Hero.WakingUp(j.done, j.total, instant(j.notBefore))
        }
    }
    asleep?.let { return Hero.Asleep(instant(it.since), instant(it.wakeAt), it.wakeKey, instant(it.wakePlanned)) }
    val next = routine.next ?: return Hero.NoRoutine
    val at = instant(next.at) ?: return Hero.NoRoutine
    val warning = j != null && j.kind == "shutdown" && j.state == "pending" && j.key == next.key
    return Hero.Scheduled(next.key, at, instant(next.planned), instant(next.wakeAt), warning, (j?.dryRun ?: false) || !routine.armed || !armed, next.wakeKey, instant(next.wakePlanned))
}

/** Tonight's shutdown skipped by the owner, if any (shown with Undo). */
fun Status.skippedTonight(now: Instant = Instant.now()): Occurrence? {
    val nextAt = instant(routine.next?.at)
    return routine.skipped.firstOrNull { s -> instant(s.at)?.let { it.isAfter(now) && (nextAt == null || it.isBefore(nextAt)) } == true }
}

fun Status.zone(): ZoneId = runCatching { ZoneId.of(timezone) }.getOrDefault(ZoneId.systemDefault())

fun Instant.clock(zone: ZoneId): String = DateTimeFormatter.ofPattern("HH:mm").withZone(zone).format(this)

fun Instant.day(zone: ZoneId, now: Instant = Instant.now()): String {
    val d = atZone(zone).toLocalDate()
    val today = now.atZone(zone).toLocalDate()
    // Within the coming night (evening to early morning) reads as tonight.
    val hour = atZone(zone).hour
    if (d == today.plusDays(1) && now.atZone(zone).hour >= 17 && hour < 6) return "Tonight"
    return when (d) {
        today -> if (isAfter(now) && atZone(zone).hour >= 17) "Tonight" else "Today"
        today.plusDays(1) -> "Tomorrow"
        today.minusDays(1) -> "Yesterday"
        else -> DateTimeFormatter.ofPattern("EEE d MMM").format(d)
    }
}

/** "1 h 52 min", "8 min", "under a minute". */
fun Duration.human(): String {
    if (isNegative || toMinutes() < 1) return "under a minute"
    val h = toHours()
    val m = toMinutes() % 60
    return when {
        h == 0L -> "$m min"
        m == 0L -> "$h h"
        else -> "$h h $m min"
    }
}

fun Ups.runtimeText(): String? = runtimeS?.let { Duration.ofSeconds(it.toLong()).human() }

val Hero.Scheduled.tag get() = "$key@${at.epochSecond}"

fun Status.reminder(lead: Int, now: Instant): Hero.Scheduled? =
    (hero(now) as? Hero.Scheduled)?.takeIf { alerts.warning && lead > 0 && it.at.isAfter(now) }
