package io.github.palermostest25.rackpilot

import android.Manifest
import android.content.Intent
import android.os.Build
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.result.contract.ActivityResultContracts
import androidx.activity.viewModels
import androidx.compose.animation.AnimatedContent
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.togetherWith
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.lifecycle.compose.LifecycleResumeEffect
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import io.github.palermostest25.rackpilot.ui.HomeScreen
import io.github.palermostest25.rackpilot.ui.PairScreen
import io.github.palermostest25.rackpilot.ui.RackPilotTheme

class MainActivity : ComponentActivity() {
    private val model: Model by viewModels()
    private val notifications = registerForActivityResult(ActivityResultContracts.RequestPermission()) {}

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge()
        handle(intent)
        setContent {
            RackPilotTheme {
                val ui by model.ui.collectAsStateWithLifecycle()
                LifecycleResumeEffect(ui.paired) {
                    model.foreground(ui.paired)
                    onPauseOrDispose { model.foreground(false) }
                }
                LaunchedEffect(ui.paired) {
                    if (ui.paired && Build.VERSION.SDK_INT >= 33) notifications.launch(Manifest.permission.POST_NOTIFICATIONS)
                }
                AnimatedContent(ui.paired, transitionSpec = { fadeIn() togetherWith fadeOut() }, label = "root") { paired ->
                    if (paired) HomeScreen(model, ui) else PairScreen(model, ui)
                }
            }
        }
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        handle(intent)
    }

    /** rackpilot://pair links opened from the camera app. */
    private fun handle(intent: Intent?) {
        val data = intent?.data?.toString() ?: return
        PairLink.parse(data)?.let { if (!model.ui.value.paired) model.pair(it) }
    }
}
