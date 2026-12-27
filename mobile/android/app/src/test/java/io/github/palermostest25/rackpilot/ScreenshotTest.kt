package io.github.palermostest25.rackpilot

import android.app.Application
import androidx.compose.ui.test.junit4.v2.createComposeRule
import androidx.compose.ui.test.onRoot
import androidx.test.core.app.ApplicationProvider
import com.github.takahirom.roborazzi.captureRoboImage
import io.github.palermostest25.rackpilot.ui.HomeScreen
import io.github.palermostest25.rackpilot.ui.PairScreen
import io.github.palermostest25.rackpilot.ui.RackPilotTheme
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import java.time.Instant
import java.time.ZoneId
import java.time.temporal.ChronoUnit

/** Renders the main screens to build/screenshots (run with -Droborazzi.test.record=true). */
@RunWith(RobolectricTestRunner::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "w411dp-h891dp-night-xxhdpi")
class ScreenshotTest {
    @get:Rule
    val compose = createComposeRule()

    private fun at(minutes: Long) = Instant.now().plus(minutes, ChronoUnit.MINUTES).truncatedTo(ChronoUnit.MINUTES).atZone(ZoneId.of("Australia/Perth")).toOffsetDateTime().toString()

    private val tail = """"hosts":[{"id":"nas","name":"TrueNAS","state":"on"},{"id":"pve","name":"proxmox","state":"on"}],"guests":{"running":37,"total":45},
        "ups":{"name":"powershield","online":true,"charge":100,"runtime_s":2460,"load_w":231},
        "last":{"id":"j0","kind":"startup","state":"completed","finished_at":"${at(-900)}","total":2,"done":2}"""

    private fun shot(name: String, body: String) {
        val status = json.decodeFromString<Status>(body)
        val model = Model(ApplicationProvider.getApplicationContext<Application>())
        compose.setContent { RackPilotTheme { HomeScreen(model, UiState(paired = true, status = status, updated = Instant.now(), url = "https://rackpilot.example.invalid:8787", pinned = true)) } }
        compose.onRoot().captureRoboImage("build/screenshots/$name.png")
    }

    @Test
    fun scheduledEarly() = shot("home-early", """{"timezone":"Australia/Perth","version":"v0.5.0","armed":true,"max_delay_min":180,
        "routine":{"name":"Night","armed":true,"next":{"key":"sched:n:d:shutdown","at":"${at(95)}","planned":"${at(215)}","wake_at":"${at(635)}"}},$tail}""")

    @Test
    fun warning() = shot("home-warning", """{"timezone":"Australia/Perth","version":"v0.5.0","armed":true,
        "routine":{"name":"Night","armed":true,"next":{"key":"k","at":"${at(8)}","planned":"${at(8)}","wake_at":"${at(428)}"}},
        "job":{"id":"j","key":"k","kind":"shutdown","state":"pending","not_before":"${at(8)}"},$tail}""")

    @Test
    fun attention() = shot("home-attention", """{"timezone":"Australia/Perth","version":"v0.9.1","armed":true,"routine":{"name":"Night","armed":true},
        "job":{"id":"j","key":"sched:n:d:shutdown","kind":"shutdown","state":"blocked","dismissible":true,"summary":"Shutdown incomplete. Not shut down: proxmox and TrueNAS. Held up by Old VM.\n\nOld VM: Proxmox no longer has a guest with ID 103. If it was deleted, remove it from RackPilot."},$tail}""")

    @Test
    fun asleep() = shot("home-asleep", """{"timezone":"Australia/Perth","version":"v0.5.0","armed":true,
        "routine":{"name":"Night","armed":true},"asleep":{"since":"${at(-60)}","wake_at":"${at(360)}"},
        "hosts":[{"id":"nas","name":"TrueNAS","state":"off"},{"id":"pve","name":"proxmox","state":"off"}],"guests":{"running":0,"total":45},
        "ups":{"name":"powershield","online":true,"charge":100,"runtime_s":9000,"load_w":38},
        "last":{"id":"j1","kind":"shutdown","state":"completed","finished_at":"${at(-60)}","total":47,"done":47}}""")

    @Test
    fun shuttingDown() = shot("home-running", """{"timezone":"Australia/Perth","armed":true,"routine":{"name":"Night","armed":true},
        "job":{"id":"j","key":"k","kind":"shutdown","state":"running","total":47,"done":19},$tail}""")

    @Test
    fun pairing() {
        val model = Model(ApplicationProvider.getApplicationContext<Application>())
        compose.setContent { RackPilotTheme { PairScreen(model, UiState()) } }
        compose.onRoot().captureRoboImage("build/screenshots/pair.png")
    }
}
