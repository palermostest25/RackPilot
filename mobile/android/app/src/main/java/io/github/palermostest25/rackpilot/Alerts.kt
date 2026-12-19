package io.github.palermostest25.rackpilot

import android.Manifest
import android.app.AlarmManager
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.core.content.ContextCompat
import androidx.work.CoroutineWorker
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.PeriodicWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withTimeoutOrNull
import java.time.Duration
import java.time.Instant
import java.util.concurrent.TimeUnit

/**
 * Shutdown alerts run on the phone: the app schedules a local alarm a few
 * minutes before the next shutdown and refreshes it in the background, so no
 * push service or cloud account is involved.
 */
object Alerts {
    // Worker, foreground refresh and notification actions must apply in order.
    val requests = Mutex()
    const val CH_WARN = "shutdown"
    const val CH_RESULT = "results"
    private const val ID_WARN = 1
    private const val ID_RESULT = 2

    fun channels(context: Context) {
        val nm = context.getSystemService(NotificationManager::class.java)
        nm.createNotificationChannel(NotificationChannel(CH_WARN, "Shutdown alerts", NotificationManager.IMPORTANCE_HIGH).apply {
            description = "Before the rack shuts down, with Delay and Skip"
        })
        nm.createNotificationChannel(NotificationChannel(CH_RESULT, "Results", NotificationManager.IMPORTANCE_DEFAULT).apply {
            description = "When the rack has shut down or started again"
        })
    }

    fun startBackground(context: Context) {
        val work = PeriodicWorkRequestBuilder<SyncWorker>(15, TimeUnit.MINUTES).build()
        WorkManager.getInstance(context).enqueueUniquePeriodicWork("sync", ExistingPeriodicWorkPolicy.KEEP, work)
    }

    fun stopAll(context: Context) {
        WorkManager.getInstance(context).cancelUniqueWork("sync")
        context.getSystemService(AlarmManager::class.java).cancel(alarmIntent(context, "", 0))
        NotificationManagerCompat.from(context).cancelAll()
    }

    fun canExact(context: Context): Boolean =
        Build.VERSION.SDK_INT < Build.VERSION_CODES.S || context.getSystemService(AlarmManager::class.java).canScheduleExactAlarms()

    private fun alarmIntent(context: Context, key: String, at: Long): PendingIntent =
        PendingIntent.getBroadcast(
            context, 10,
            Intent(context, AlertReceiver::class.java).setAction(AlertReceiver.ALERT).putExtra("key", key).putExtra("at", at),
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )

    /** Schedules (or replaces) the alarm for the status's next shutdown. */
    @Synchronized
    fun schedule(context: Context, status: Status, store: Store, actionKey: String? = null) {
        val am = context.getSystemService(AlarmManager::class.java)
        val now = Instant.now()
        val hero = status.reminder(store.leadMinutes, now)
        val notifications = NotificationManagerCompat.from(context)
        if (hero == null || hero.tag != store.alerted || actionKey != null) notifications.cancel(ID_WARN)
        if (hero == null || hero.tag == store.alerted) {
            am.cancel(alarmIntent(context, "", 0))
            return
        }
        val fireAt = hero.at.minus(Duration.ofMinutes(store.leadMinutes.toLong()))
        if (!fireAt.isAfter(now)) {
            am.cancel(alarmIntent(context, "", 0))
            // The action already has its own confirmation.
            if (hero.key == actionKey || warn(context, status, hero)) store.alerted = hero.tag
            return
        }
        val pi = alarmIntent(context, hero.key, hero.at.epochSecond)
        if (canExact(context)) {
            am.setExactAndAllowWhileIdle(AlarmManager.RTC_WAKEUP, fireAt.toEpochMilli(), pi)
        } else {
            am.setAndAllowWhileIdle(AlarmManager.RTC_WAKEUP, fireAt.toEpochMilli(), pi)
        }
    }

    private fun warn(context: Context, status: Status, hero: Hero.Scheduled): Boolean {
        val zone = status.zone()
        val left = Duration.between(Instant.now(), hero.at)
        val delay = if (status.maxDelayMin in 1..59) status.maxDelayMin else 60
        val n = NotificationCompat.Builder(context, CH_WARN)
            .setSmallIcon(R.drawable.ic_stat_moon)
            .setContentTitle("Rack shuts down at ${hero.at.clock(zone)}")
            .setContentText(buildString {
                append("In ${left.human()}.")
                hero.wake?.let { append(" Wakes at ${it.clock(zone)}.") }
                if (hero.dryRun) append(" Dry run: nothing powers off.")
            })
            .setCategory(NotificationCompat.CATEGORY_REMINDER)
            .setPriority(NotificationCompat.PRIORITY_HIGH)
            .setContentIntent(openApp(context))
            .setAutoCancel(true)
            .setTimeoutAfter(left.toMillis().coerceAtLeast(1))
            .addAction(0, if (delay == 60) "Delay 1 h" else "Delay $delay min", action(context, AlertReceiver.DELAY, hero.tag, delay))
            .addAction(0, "Skip tonight", action(context, AlertReceiver.SKIP, hero.tag, 0))
            .build()
        return post(context, ID_WARN, n)
    }

    fun result(context: Context, title: String, text: String) {
        val n = NotificationCompat.Builder(context, CH_RESULT)
            .setSmallIcon(R.drawable.ic_stat_moon)
            .setContentTitle(title)
            .setContentText(text)
            .setStyle(NotificationCompat.BigTextStyle().bigText(text))
            .setContentIntent(openApp(context))
            .setAutoCancel(true)
            .build()
        post(context, ID_RESULT, n)
    }

    fun replaceWarn(context: Context, title: String, text: String) {
        val n = NotificationCompat.Builder(context, CH_WARN)
            .setSmallIcon(R.drawable.ic_stat_moon)
            .setContentTitle(title)
            .setContentText(text)
            .setContentIntent(openApp(context))
            .setAutoCancel(true)
            .setSilent(true)
            .build()
        post(context, 3, n)
    }

    private fun post(context: Context, id: Int, n: android.app.Notification): Boolean {
        if (Build.VERSION.SDK_INT >= 33 && ContextCompat.checkSelfPermission(context, Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) return false
        NotificationManagerCompat.from(context).notify(id, n)
        return true
    }

    private fun openApp(context: Context): PendingIntent = PendingIntent.getActivity(
        context, 0, Intent(context, MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP),
        PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
    )

    private fun action(context: Context, what: String, key: String, minutes: Int): PendingIntent = PendingIntent.getBroadcast(
        context, (what + key).hashCode(),
        Intent(context, AlertReceiver::class.java).setAction(what).putExtra("key", key).putExtra("minutes", minutes),
        PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
    )

    /** Fetch, remember, reschedule and report finished nights. */
    suspend fun sync(context: Context): Status? = requests.withLock {
        val store = Store(context)
        val pairing = store.pairing ?: return null
        val status = try {
            pairing.api().status()
        } catch (e: ApiException) {
            if (e.unauthorized && store.pairing == pairing) {
                store.pairing = null
                stopAll(context)
            }
            return null
        }
        if (store.pairing != pairing) return null
        store.lastStatus = status
        schedule(context, status, store)
        report(context, status, store)
        return status
    }

    private fun report(context: Context, status: Status, store: Store) {
        val last = status.last
        val tag = last?.let { it.id + ":" + it.state } ?: "none"
        val changed = store.lastResult.isNotEmpty() && store.lastResult != tag
        if (store.lastResult != tag) store.lastResult = tag
        val blocked = status.job?.takeIf { it.state == "blocked" }
        if (blocked != null && store.blocked != blocked.id) {
            store.blocked = blocked.id
            if (status.alerts.allows(blocked)) {
                result(context, "Rack needs attention", blocked.summary.ifBlank { "A step is blocked. Open RackPilot for details." })
                return
            }
        }
        if (!changed || last == null || !status.alerts.allows(last)) return
        val zone = status.zone()
        when {
            last.kind == "shutdown" && last.state == "completed" ->
                result(context, "Rack is asleep", status.asleep?.wakeAt?.let { instant(it) }?.let { "Everything shut down cleanly. Wakes at ${it.clock(zone)}." } ?: "Everything shut down cleanly.")
            last.kind == "startup" && last.state == "completed" ->
                result(context, "Rack is back up", "Hosts started. ${status.guests.running} of ${status.guests.total} guests running.")
            last.state == "failed" || last.state == "aborted" || last.state == "blocked" ->
                result(context, "${last.kind.replaceFirstChar { it.uppercase() }} needs attention", last.summary.ifBlank { "Open RackPilot to see what happened." })
        }
    }
}

class SyncWorker(context: Context, params: WorkerParameters) : CoroutineWorker(context, params) {
    override suspend fun doWork(): Result {
        Alerts.sync(applicationContext)
        return Result.success()
    }
}

class BootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        val store = Store(context)
        if (store.pairing == null) return
        Alerts.startBackground(context)
        store.lastStatus?.let { Alerts.schedule(context, it, store) }
    }
}

class AlertReceiver : BroadcastReceiver() {
    companion object {
        const val ALERT = "io.github.palermostest25.rackpilot.ALERT"
        const val DELAY = "io.github.palermostest25.rackpilot.DELAY"
        const val SKIP = "io.github.palermostest25.rackpilot.SKIP"
    }

    override fun onReceive(context: Context, intent: Intent) {
        val pending = goAsync()
        CoroutineScope(Dispatchers.IO).launch {
            try {
                handle(context, intent)
            } finally {
                pending.finish()
            }
        }
    }

    private suspend fun handle(context: Context, intent: Intent) {
        val store = Store(context)
        val pairing = store.pairing ?: return
        val key = intent.getStringExtra("key") ?: return
        when (intent.action) {
            ALERT -> {
                // Reconcile even stale alarms against the latest routing and lead.
                if (withTimeoutOrNull(8_000) { Alerts.sync(context) } == null) {
                    Alerts.requests.withLock {
                        if (store.pairing == pairing) store.lastStatus?.let { Alerts.schedule(context, it, store) }
                    }
                }
            }
            DELAY, SKIP -> Alerts.requests.withLock {
                if (store.pairing != pairing) return
                val hero = store.lastStatus?.reminder(store.leadMinutes, Instant.now()) ?: return
                if (hero.tag != key || store.alerted != key) return
                val skip = intent.action == SKIP
                try {
                    val status = if (skip) pairing.api().routine("skip", hero.key) else pairing.api().routine("delay", hero.key, minutes = intent.getIntExtra("minutes", 60))
                    if (store.pairing != pairing) return
                    store.lastStatus = status
                    val zone = status.zone()
                    val next = status.hero() as? Hero.Scheduled
                    if (skip) {
                        Alerts.replaceWarn(context, "Skipped tonight", "The rack stays on tonight." + (next?.let { " Next shutdown ${it.at.day(zone).lowercase()} at ${it.at.clock(zone)}." } ?: ""))
                    } else {
                        Alerts.replaceWarn(context, "Delayed", next?.let { "The rack now shuts down at ${it.at.clock(zone)}." } ?: "Shutdown delayed.")
                    }
                    Alerts.schedule(context, status, store, hero.key)
                } catch (e: ApiException) {
                    if (store.pairing != pairing) return
                    if (e.unauthorized) {
                        store.pairing = null
                        Alerts.stopAll(context)
                        return
                    }
                    Alerts.replaceWarn(context, if (skip) "Couldn't skip" else "Couldn't delay", e.message ?: "Try again in the app.")
                }
            }
        }
    }
}
