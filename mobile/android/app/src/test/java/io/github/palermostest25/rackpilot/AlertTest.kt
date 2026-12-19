package io.github.palermostest25.rackpilot

import android.app.AlarmManager
import android.app.NotificationManager
import android.content.Context
import androidx.test.core.app.ApplicationProvider
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.time.Instant

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35])
class AlertTest {
    @Test
    fun cancelsStaleAlarmsAndDoesNotRepeatDismissedWarnings() {
        val context = ApplicationProvider.getApplicationContext<Context>()
        shadowOf(context as android.app.Application).grantPermissions(android.Manifest.permission.POST_NOTIFICATIONS)
        val alarms = shadowOf(context.getSystemService(AlarmManager::class.java))
        val notifications = context.getSystemService(NotificationManager::class.java)
        val store = Store(context)
        fun scheduled(seconds: Long) = Status(routine = Routine(next = Occurrence("k", Instant.now().plusSeconds(seconds).toString())))
        val future = scheduled(3600)
        Alerts.schedule(context, future, store)
        assertTrue(alarms.scheduledAlarms.isNotEmpty())
        Alerts.schedule(context, future.copy(alerts = AlertRoutes(warning = false)), store)
        assertTrue(alarms.scheduledAlarms.isEmpty())
        val due = scheduled(120)
        Alerts.schedule(context, due, store)
        assertEquals(1, notifications.activeNotifications.size)
        notifications.cancelAll()
        Alerts.schedule(context, due, store)
        assertTrue(notifications.activeNotifications.isEmpty())
        val changed = scheduled(180)
        Alerts.schedule(context, changed, store, actionKey = "k")
        Alerts.schedule(context, changed, store)
        assertTrue(notifications.activeNotifications.isEmpty())
    }
}
