package io.github.palermostest25.rackpilot.ui

import androidx.compose.animation.AnimatedContent
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.core.Animatable
import androidx.compose.animation.core.LinearEasing
import androidx.compose.animation.core.RepeatMode
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.tween
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.togetherWith
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.IntrinsicSize
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.safeDrawing
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.windowInsetsPadding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.AcUnit
import androidx.compose.material.icons.rounded.Bedtime
import androidx.compose.material.icons.rounded.BatteryChargingFull
import androidx.compose.material.icons.rounded.CalendarMonth
import androidx.compose.material.icons.rounded.Check
import androidx.compose.material.icons.rounded.ChevronRight
import androidx.compose.material.icons.rounded.Dns
import androidx.compose.material.icons.rounded.Shield
import androidx.compose.material.icons.rounded.History
import androidx.compose.material.icons.rounded.PowerSettingsNew
import androidx.compose.material.icons.rounded.Restore
import androidx.compose.material.icons.rounded.Schedule
import androidx.compose.material.icons.rounded.Settings
import androidx.compose.material.icons.rounded.SkipNext
import androidx.compose.material.icons.rounded.Timer
import androidx.compose.material.icons.rounded.Tune
import androidx.compose.material.icons.automirrored.rounded.Undo
import androidx.compose.material.icons.rounded.ViewInAr
import androidx.compose.material.icons.rounded.WarningAmber
import androidx.compose.material.icons.rounded.WbSunny
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilledTonalButton
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.pulltorefresh.PullToRefreshBox
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.hapticfeedback.HapticFeedbackType
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.platform.LocalHapticFeedback
import androidx.compose.ui.semantics.onClick
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import io.github.palermostest25.rackpilot.Hero
import io.github.palermostest25.rackpilot.Model
import io.github.palermostest25.rackpilot.Status
import io.github.palermostest25.rackpilot.UiState
import io.github.palermostest25.rackpilot.clock
import io.github.palermostest25.rackpilot.day
import io.github.palermostest25.rackpilot.hero
import io.github.palermostest25.rackpilot.human
import io.github.palermostest25.rackpilot.instant
import io.github.palermostest25.rackpilot.runtimeText
import io.github.palermostest25.rackpilot.skippedTonight
import io.github.palermostest25.rackpilot.zone
import io.github.palermostest25.rackpilot.tag
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import java.time.Duration
import java.time.Instant
import kotlin.math.roundToInt
import kotlin.random.Random

/** Current time, ticking once a second for countdowns. */
@Composable
fun rememberNow(): Instant {
    val now by produceState(Instant.now()) {
        while (true) {
            value = Instant.now()
            delay(1000)
        }
    }
    return now
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun HomeScreen(model: Model, ui: UiState) {
    val snack = remember { SnackbarHostState() }
    var settings by rememberSaveable { mutableStateOf(false) }
    var scheduleSheet by rememberSaveable { mutableStateOf(false) }
    var outageSheet by rememberSaveable { mutableStateOf(false) }
    var coolerTimerId by rememberSaveable { mutableStateOf<String?>(null) }
    var coolerRuleId by rememberSaveable { mutableStateOf<String?>(null) }
    var timeSheet by rememberSaveable { mutableStateOf(false) }
    var wakeSheet by rememberSaveable { mutableStateOf(false) }
    var confirmSkip by rememberSaveable { mutableStateOf(false) }
    LaunchedEffect(ui.message) {
        ui.message?.let {
            snack.showSnackbar(it)
            model.consumeMessage()
        }
    }
    val status = ui.status
    Scaffold(
        snackbarHost = { SnackbarHost(snack) },
        containerColor = MaterialTheme.colorScheme.background,
        contentWindowInsets = WindowInsets(0),
    ) { pad ->
        PullToRefreshBox(isRefreshing = ui.loading, onRefresh = { model.refresh() }, modifier = Modifier.padding(pad).fillMaxSize()) {
            Column(
                Modifier
                    .fillMaxSize()
                    .verticalScroll(rememberScrollState())
                    .windowInsetsPadding(WindowInsets.safeDrawing)
                    .padding(horizontal = 18.dp, vertical = 8.dp),
                verticalArrangement = Arrangement.spacedBy(14.dp),
            ) {
                Header(status, ui, onSettings = { settings = true })
                if (status == null) {
                    Placeholder(ui.error)
                } else {
                    val now = rememberNow()
                    val hero = status.hero(now)
                    HeroCard(status, hero, now)
                    status.job?.takeIf { hero is Hero.NeedsAttention && it.dismissible && it.key.isNotBlank() }?.let { job ->
                        Action(Icons.Rounded.Check, "Dismiss", ui.busy == "dismiss", ui.busy == null, Modifier.fillMaxWidth()) {
                            model.act("dismiss", "dismiss", job.key, done = "Dismissed")
                        }
                    }
                    status.skippedTonight(now)?.let { skipped ->
                        SkippedBanner(status, skipped.at, busy = ui.busy != null) {
                            model.act("unskip", "unskip", skipped.key, done = "Tonight's shutdown is back on")
                        }
                    }
                    if (hero is Hero.Scheduled) {
                        Controls(
                            status, hero, ui.busy,
                            onNow = { model.act("now", "now", hero.key, done = "Shutting down in a minute") },
                            onTime = { timeSheet = true },
                            onWakeTime = { wakeSheet = true },
                            onSkip = { confirmSkip = true },
                            onReset = {
                                if (hero.early) model.act("reset", "reset", hero.key, done = "Back to the usual time")
                                else model.act("reset", "set", hero.key, at = hero.planned, done = "Back to the usual time")
                            },
                        )
                    }
                    if (hero is Hero.Asleep && hero.wakeKey != null) {
                        AsleepControls(
                            status, hero, ui.busy,
                            onWakeNow = { model.act("wake_now", "wake_now", hero.wakeKey, done = "Waking up the rack") },
                            onWakeTime = { wakeSheet = true },
                            onResetWake = { model.act("reset_wake", "reset_wake", hero.wakeKey, done = "Wake-up back to usual time") },
                        )
                    }
                    Tiles(status)
                    status.climate.forEach { device ->
                        CoolerTile(
                            device = device,
                            zone = status.zone(),
                            now = now,
                            busy = ui.busy != null,
                            onCommand = { cmd -> model.climateCommand(device.id, device.name, cmd) },
                            onOpenTimer = { coolerTimerId = device.id },
                            onOpenRule = { coolerRuleId = device.id },
                        )
                    }
                    if (status.routine.id.isNotBlank()) {
                        ScheduleTile(status.routine, enabled = ui.busy == null) { scheduleSheet = true }
                    }
                    status.outage?.takeIf { it.id.isNotBlank() }?.let { outage ->
                        OutageTile(outage, masterArmed = status.armed, enabled = ui.busy == null) { outageSheet = true }
                    }
                    LastRun(status)
                    if (ui.error != null) ErrorNote(ui.error)
                }
                Spacer(Modifier.height(24.dp))
            }
        }
    }
    val hero = status?.hero()
    if (timeSheet && status != null && hero is Hero.Scheduled) {
        TimeSheet(status, hero, onDismiss = { timeSheet = false }) { at, label ->
            timeSheet = false
            model.act("set", "set", hero.key, at = at, done = label)
        }
    }
    if (wakeSheet && status != null) {
        val (wakeKey, wakeAt, wakePlanned, after) = when (hero) {
            is Hero.Asleep -> Quad(hero.wakeKey, hero.wake, hero.wakePlanned, null)
            is Hero.Scheduled -> Quad(hero.wakeKey, hero.wake, hero.wakePlanned, hero.at)
            else -> Quad(null, null, null, null)
        }
        if (wakeKey != null && wakeAt != null) {
            WakeSheet(
                status = status,
                at = wakeAt,
                planned = wakePlanned ?: wakeAt,
                after = after,
                onDismiss = { wakeSheet = false },
                onSet = { at, label ->
                    wakeSheet = false
                    model.act("set_wake", "set_wake", wakeKey, at = at, done = label)
                },
                onReset = {
                    wakeSheet = false
                    model.act("reset_wake", "reset_wake", wakeKey, done = "Wake-up back to usual time")
                },
            )
        }
    }
    if (scheduleSheet && status != null && status.routine.id.isNotBlank()) {
        ScheduleSheet(model, ui, status.routine, onDismiss = { scheduleSheet = false })
    }
    if (outageSheet && status != null) {
        status.outage?.takeIf { it.id.isNotBlank() }?.let { outage ->
            OutageSheet(model, ui, outage, onDismiss = { outageSheet = false })
        }
    }
    if (coolerTimerId != null && status != null) {
        status.climate.firstOrNull { it.id == coolerTimerId }?.let { device ->
            CoolerTimerSheet(device, status.zone(), busy = ui.busy != null, onDismiss = { coolerTimerId = null }) { runSec ->
                model.climateCommand(device.id, device.name, "on", runSec = runSec)
            }
        }
    }
    if (coolerRuleId != null && status != null) {
        status.climate.firstOrNull { it.id == coolerRuleId }?.let { device ->
            CoolerRuleSheet(model, ui, device, onDismiss = { coolerRuleId = null })
        }
    }
    if (confirmSkip && hero is Hero.Scheduled) {
        AlertDialog(
            onDismissRequest = { confirmSkip = false },
            icon = { Icon(Icons.Rounded.SkipNext, null) },
            title = { Text("Skip tonight?") },
            text = { Text("The rack stays on tonight and the usual routine continues tomorrow.") },
            confirmButton = {
                TextButton(onClick = {
                    confirmSkip = false
                    model.act("skip", "skip", hero.key, done = "Skipped tonight")
                }) { Text("Skip tonight") }
            },
            dismissButton = { TextButton(onClick = { confirmSkip = false }) { Text("Keep") } },
        )
    }
    if (settings) SettingsSheet(model, ui, onDismiss = { settings = false })
}

@Composable
private fun Header(status: Status?, ui: UiState, onSettings: () -> Unit) {
    Row(Modifier.fillMaxWidth().padding(top = 6.dp), verticalAlignment = Alignment.CenterVertically) {
        Column(Modifier.weight(1f)) {
            Text(status?.routine?.name?.ifBlank { null } ?: "RackPilot", style = MaterialTheme.typography.headlineSmall)
            val online = ui.error == null && ui.updated != null
            Row(verticalAlignment = Alignment.CenterVertically) {
                Box(Modifier.size(7.dp).clip(CircleShape).background(if (online) Good else MaterialTheme.colorScheme.onSurfaceVariant))
                Spacer(Modifier.width(6.dp))
                Text(
                    when {
                        online -> "Live" + (status?.version?.let { " · $it" } ?: "")
                        ui.updated != null || status != null -> "Offline · last known state"
                        else -> "Connecting…"
                    },
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }
        IconButton(onClick = onSettings) { Icon(Icons.Rounded.Settings, "Settings") }
    }
}

@Composable
private fun Placeholder(error: String?) {
    Surface(shape = RoundedCornerShape(28.dp), color = MaterialTheme.colorScheme.surfaceContainer, modifier = Modifier.fillMaxWidth().height(260.dp)) {
        Box(contentAlignment = Alignment.Center) {
            Text(error ?: "Loading…", textAlign = TextAlign.Center, modifier = Modifier.padding(24.dp), color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
    }
}

@Composable
private fun HeroCard(status: Status, hero: Hero, now: Instant) {
    val zone = status.zone()
    val sky = when (hero) {
        is Hero.Scheduled -> if (hero.warning) Skies.warning else Skies.night
        is Hero.ShuttingDown -> Skies.working
        is Hero.Asleep -> Skies.asleep
        is Hero.WakingUp -> Skies.morning
        is Hero.NeedsAttention -> Skies.trouble
        Hero.NoRoutine -> Skies.idle
    }
    Box(
        Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(30.dp))
            .background(sky)
            .padding(24.dp),
    ) {
        if (hero is Hero.Asleep || (hero is Hero.Scheduled && !hero.warning)) Stars(Modifier.matchParentSize())
        AnimatedContent(targetState = hero::class, transitionSpec = { fadeIn(tween(400)) togetherWith fadeOut(tween(250)) }, label = "hero") { _ ->
            Column(verticalArrangement = Arrangement.spacedBy(6.dp)) {
                val white = Color.White
                val soft = Color.White.copy(alpha = 0.72f)
                when (hero) {
                    is Hero.Scheduled -> {
                        Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                            Icon(if (hero.warning) Icons.Rounded.WarningAmber else Icons.Rounded.Bedtime, null, tint = if (hero.warning) white else Moon)
                            Text(if (hero.warning) "Shutting down soon" else "${hero.at.day(zone, now)} the rack sleeps at", color = soft, style = MaterialTheme.typography.titleSmall)
                        }
                        Text(hero.at.clock(zone), color = white, style = MaterialTheme.typography.displayLarge.merge(Tabular))
                        Text(if (hero.at.isAfter(now)) "in " + Duration.between(now, hero.at).human() else "Waiting for an update", color = white, style = MaterialTheme.typography.titleLarge.merge(Tabular))
                        Row(horizontalArrangement = Arrangement.spacedBy(8.dp), modifier = Modifier.padding(top = 6.dp)) {
                            if (hero.early) Chip("Early")
                            if (hero.delayed) Chip("Delayed")
                            hero.wake?.let {
                                val tag = if (hero.wakeEarly) " · early" else if (hero.wakeDelayed) " · later" else ""
                                Chip("Wakes ${it.clock(zone)}$tag")
                            }
                            if (hero.dryRun) Chip("Dry run")
                        }
                        if (hero.dryRun) Text("Automation is not armed, so nothing powers off.", color = soft, style = MaterialTheme.typography.bodySmall)
                    }
                    is Hero.ShuttingDown -> {
                        Text("Shutting down", color = white, style = MaterialTheme.typography.displayMedium)
                        Progress(hero.done, hero.total)
                        Text("${hero.done} of ${hero.total} steps" + if (hero.dryRun) " · dry run" else "", color = soft)
                    }
                    is Hero.WakingUp -> {
                        Icon(Icons.Rounded.WbSunny, null, tint = white)
                        Text("Starting up", color = white, style = MaterialTheme.typography.displayMedium)
                        Progress(hero.done, hero.total)
                        Text("Starting hosts · ${hero.done} of ${hero.total} steps", color = soft)
                    }
                    is Hero.Asleep -> {
                        Icon(Icons.Rounded.Bedtime, null, tint = Moon)
                        Text("Asleep", color = white, style = MaterialTheme.typography.displayLarge)
                        hero.wake?.let {
                            Text(if (it.isAfter(now)) "Wakes at ${it.clock(zone)} · in ${Duration.between(now, it).human()}" else "Waiting for wake status", color = white, style = MaterialTheme.typography.titleMedium.merge(Tabular))
                            if (hero.wakeMoved) {
                                Row(Modifier.padding(top = 4.dp)) { Chip(if (hero.wakeEarly) "Early wake" else "Later wake") }
                            }
                        }
                        hero.since?.let { Text("Off since ${it.clock(zone)}", color = soft) }
                    }
                    is Hero.NeedsAttention -> {
                        Icon(Icons.Rounded.WarningAmber, null, tint = white)
                        Text("Needs attention", color = white, style = MaterialTheme.typography.displayMedium)
                        Text(hero.summary, color = soft)
                    }
                    Hero.NoRoutine -> {
                        Text("No routine", color = white, style = MaterialTheme.typography.displayMedium)
                        Text("Set up the nightly routine in RackPilot on your computer.", color = soft)
                    }
                }
            }
        }
    }
}

@Composable
private fun Stars(modifier: Modifier) {
    val seeds = remember { List(26) { Triple(Random.nextFloat(), Random.nextFloat(), Random.nextFloat()) } }
    val twinkle by rememberInfiniteTransition(label = "stars").animateFloat(0.25f, 1f, infiniteRepeatable(tween(2600, easing = LinearEasing), RepeatMode.Reverse), label = "twinkle")
    Canvas(modifier) {
        seeds.forEachIndexed { i, (x, y, r) ->
            val a = if (i % 3 == 0) twinkle else 1.25f - twinkle
            drawCircle(Color.White.copy(alpha = (0.15f + 0.45f * r) * a.coerceIn(0f, 1f)), radius = 1.dp.toPx() + r * 1.4.dp.toPx(), center = Offset(x * size.width, y * size.height))
        }
    }
}

@Composable
private fun Chip(text: String) {
    Text(
        text,
        color = Color.White,
        style = MaterialTheme.typography.labelMedium,
        modifier = Modifier.clip(CircleShape).background(Color.White.copy(alpha = 0.16f)).padding(horizontal = 10.dp, vertical = 5.dp),
    )
}

@Composable
private fun Progress(done: Int, total: Int) {
    LinearProgressIndicator(
        progress = { if (total == 0) 0f else done.toFloat() / total },
        modifier = Modifier.fillMaxWidth().height(8.dp).clip(CircleShape),
        color = Color.White,
        trackColor = Color.White.copy(alpha = 0.2f),
        drawStopIndicator = {},
    )
}

@Composable
private fun SkippedBanner(status: Status, at: String, busy: Boolean, onUndo: () -> Unit) {
    val zone = status.zone()
    Surface(shape = RoundedCornerShape(20.dp), color = MaterialTheme.colorScheme.surfaceContainer) {
        Row(Modifier.fillMaxWidth().padding(16.dp), verticalAlignment = Alignment.CenterVertically) {
            Icon(Icons.Rounded.SkipNext, null, tint = MaterialTheme.colorScheme.primary)
            Spacer(Modifier.width(12.dp))
            Column(Modifier.weight(1f)) {
                Text("Skipped tonight", style = MaterialTheme.typography.titleSmall)
                Text("The ${instant(at)?.clock(zone)} shutdown won't run.", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            TextButton(onClick = onUndo, enabled = !busy) {
                Icon(Icons.AutoMirrored.Rounded.Undo, null, Modifier.size(18.dp))
                Spacer(Modifier.width(6.dp))
                Text("Undo")
            }
        }
    }
}

private data class Quad<A, B, C, D>(val a: A, val b: B, val c: C, val d: D)

@Composable
private fun AsleepControls(
    status: Status,
    hero: Hero.Asleep,
    busy: String?,
    onWakeNow: () -> Unit,
    onWakeTime: () -> Unit,
    onResetWake: () -> Unit,
) {
    val zone = status.zone()
    Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
        HoldButton(
            label = "Hold to wake up now",
            busy = busy == "wake_now",
            enabled = busy == null,
            icon = Icons.Rounded.WbSunny,
            tint = Warn,
            confirmTitle = "Wake up now?",
            confirmAction = "Wake up",
            onConfirm = onWakeNow,
        )
        if (hero.wake != null) {
            Action(Icons.Rounded.Schedule, "Change wake time", busy == "set_wake", busy == null, Modifier.fillMaxWidth(), onWakeTime)
        }
        AnimatedVisibility(hero.wakeMoved && hero.wakePlanned != null) {
            Action(Icons.Rounded.Restore, "Back to ${hero.wakePlanned?.clock(zone)}", busy == "reset_wake", busy == null, Modifier.fillMaxWidth(), onResetWake)
        }
    }
}

@Composable
private fun Controls(
    status: Status,
    hero: Hero.Scheduled,
    busy: String?,
    onNow: () -> Unit,
    onTime: () -> Unit,
    onWakeTime: () -> Unit,
    onSkip: () -> Unit,
    onReset: () -> Unit,
) {
    val zone = status.zone()
    Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
        androidx.compose.runtime.key(hero.tag) {
            HoldButton("Hold to shut down now", busy = busy == "now", enabled = busy == null, onConfirm = onNow)
        }
        Row(horizontalArrangement = Arrangement.spacedBy(10.dp)) {
            Action(Icons.Rounded.Schedule, "Change time", busy == "set", busy == null, Modifier.weight(1f), onTime)
            Action(Icons.Rounded.SkipNext, "Skip tonight", busy == "skip", busy == null, Modifier.weight(1f), onSkip)
        }
        if (hero.wakeKey != null && hero.wake != null) {
            Action(
                Icons.Rounded.WbSunny,
                "Wake time · ${hero.wake.clock(zone)}" + if (hero.wakeMoved) " (custom)" else "",
                busy == "set_wake",
                busy == null,
                Modifier.fillMaxWidth(),
                onWakeTime,
            )
        }
        AnimatedVisibility(hero.early || hero.delayed) {
            Action(Icons.Rounded.Restore, "Back to ${hero.planned?.clock(zone)}", busy == "reset", busy == null, Modifier.fillMaxWidth(), onReset)
        }
    }
}

@Composable
private fun ScheduleTile(routine: io.github.palermostest25.rackpilot.Routine, enabled: Boolean, onClick: () -> Unit) {
    Surface(
        shape = RoundedCornerShape(22.dp),
        color = MaterialTheme.colorScheme.surfaceContainer,
        modifier = Modifier.fillMaxWidth().clip(RoundedCornerShape(22.dp)).clickable(enabled = enabled, onClick = onClick),
    ) {
        Row(Modifier.padding(16.dp), verticalAlignment = Alignment.CenterVertically) {
            Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Icon(Icons.Rounded.CalendarMonth, null, Modifier.size(18.dp), tint = MaterialTheme.colorScheme.primary)
                    Spacer(Modifier.width(8.dp))
                    Text("Permanent schedule", style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
                Text(
                    if (routine.startEnabled) "${routine.shutdownAt} – ${routine.startAt}" else "Shuts down at ${routine.shutdownAt}",
                    style = MaterialTheme.typography.titleLarge.merge(Tabular),
                )
                Text(
                    routine.daysSummary() + if (routine.warningMin > 0) " · ${routine.warningMin} min warning" else "",
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            Icon(Icons.Rounded.ChevronRight, null, tint = MaterialTheme.colorScheme.onSurfaceVariant)
        }
    }
}

@Composable
private fun OutageTile(outage: io.github.palermostest25.rackpilot.OutageConfig, masterArmed: Boolean, enabled: Boolean, onClick: () -> Unit) {
    val live = outage.armed && masterArmed
    Surface(
        shape = RoundedCornerShape(22.dp),
        color = MaterialTheme.colorScheme.surfaceContainer,
        modifier = Modifier.fillMaxWidth().clip(RoundedCornerShape(22.dp)).clickable(enabled = enabled, onClick = onClick),
    ) {
        Row(Modifier.padding(16.dp), verticalAlignment = Alignment.CenterVertically) {
            Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    Icon(Icons.Rounded.Shield, null, Modifier.size(18.dp), tint = MaterialTheme.colorScheme.primary)
                    Text("Power outage", style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    Text(if (live) "Armed" else "Off", style = MaterialTheme.typography.labelSmall, color = if (live) Good else Warn)
                }
                Text(outage.summary(), style = MaterialTheme.typography.titleSmall)
                Text(
                    "Wait ${outage.graceMin} min on battery" + if (outage.recoveryMode == "remain_off") "" else " · ${outage.recoveryStableMin} min steady mains",
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            Icon(Icons.Rounded.ChevronRight, null, tint = MaterialTheme.colorScheme.onSurfaceVariant)
        }
    }
}

@Composable
private fun Action(icon: ImageVector, label: String, busy: Boolean, enabled: Boolean, modifier: Modifier, onClick: () -> Unit) {
    FilledTonalButton(onClick = onClick, enabled = enabled, modifier = modifier.height(56.dp), shape = RoundedCornerShape(18.dp)) {
        Icon(icon, null, Modifier.size(20.dp))
        Spacer(Modifier.width(8.dp))
        Text(if (busy) "Working…" else label)
    }
}

/** Press and hold for 1.2 seconds; releasing early cancels. */
@Composable
fun HoldButton(
    label: String,
    busy: Boolean,
    enabled: Boolean,
    icon: ImageVector = Icons.Rounded.PowerSettingsNew,
    tint: Color = MaterialTheme.colorScheme.error,
    confirmTitle: String = "Shut down now?",
    confirmAction: String = "Shut down",
    onConfirm: () -> Unit,
) {
    var confirm by remember { mutableStateOf(false) }
    val progress = remember { Animatable(0f) }
    val scope = rememberCoroutineScope()
    val haptic = LocalHapticFeedback.current
    val shape = RoundedCornerShape(20.dp)
    if (confirm) {
        AlertDialog(
            onDismissRequest = { confirm = false },
            title = { Text(confirmTitle) },
            confirmButton = { TextButton(enabled = enabled, onClick = { confirm = false; onConfirm() }) { Text(confirmAction) } },
            dismissButton = { TextButton(onClick = { confirm = false }) { Text("Cancel") } },
        )
    }
    val scale = 1f - 0.03f * progress.value
    Box(
        Modifier
            .fillMaxWidth()
            .height(64.dp)
            .graphicsLayer { scaleX = scale; scaleY = scale }
            .clip(shape)
            .background(tint.copy(alpha = if (enabled) 0.16f else 0.08f))
            .semantics { onClick(label = label) { if (enabled) confirm = true; enabled } }
            .pointerInput(enabled) {
                if (!enabled) return@pointerInput
                detectTapGestures(onPress = {
                    haptic.performHapticFeedback(HapticFeedbackType.LongPress)
                    // The system animation scale can be zero. Measure the hold separately.
                    val animation = scope.launch { progress.animateTo(1f, tween(1200, easing = LinearEasing)) }
                    try {
                        if (kotlinx.coroutines.withTimeoutOrNull(1200) { tryAwaitRelease() } == null) {
                            haptic.performHapticFeedback(HapticFeedbackType.Confirm)
                            onConfirm()
                        }
                    } finally {
                        animation.cancel()
                        scope.launch { progress.animateTo(0f, tween(250)) }
                    }
                })
            },
        contentAlignment = Alignment.Center,
    ) {
        Box(Modifier.fillMaxSize().graphicsLayer { scaleX = progress.value; transformOrigin = androidx.compose.ui.graphics.TransformOrigin(0f, 0.5f) }.background(tint.copy(alpha = 0.85f)))
        Row(verticalAlignment = Alignment.CenterVertically) {
            Icon(icon, null, tint = if (progress.value > 0.45f) Color.White else tint)
            Spacer(Modifier.width(10.dp))
            Text(
                if (busy) "Starting…" else label,
                style = MaterialTheme.typography.titleMedium,
                color = if (progress.value > 0.45f) Color.White else tint,
            )
        }
    }
}

@Composable
private fun Tiles(status: Status) {
    Row(Modifier.height(IntrinsicSize.Min), horizontalArrangement = Arrangement.spacedBy(10.dp)) {
        Tile(Icons.Rounded.Dns, "Hosts", Modifier.weight(1f).fillMaxHeight()) {
            if (status.hosts.isEmpty()) Text("—", style = MaterialTheme.typography.titleLarge)
            status.hosts.forEach { h ->
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Box(Modifier.size(8.dp).clip(CircleShape).background(stateColor(h.state)))
                    Spacer(Modifier.width(8.dp))
                    Text(h.name, style = MaterialTheme.typography.bodyMedium, maxLines = 1, modifier = Modifier.weight(1f))
                    Text(h.state, style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
            }
        }
        Tile(Icons.Rounded.ViewInAr, "Guests", Modifier.weight(1f).fillMaxHeight()) {
            Text("${status.guests.running}", style = MaterialTheme.typography.headlineMedium.merge(Tabular))
            Text("of ${status.guests.total} running", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
    }
    status.ups?.let { u ->
        Tile(Icons.Rounded.BatteryChargingFull, u.name.ifBlank { "UPS" }, Modifier.fillMaxWidth()) {
            Row(horizontalArrangement = Arrangement.spacedBy(18.dp), verticalAlignment = Alignment.Bottom) {
                Stat(u.charge?.let { "${it.roundToInt()}%" } ?: "—", "charge")
                Stat(u.loadW?.let { "${it.roundToInt()} W" } ?: u.loadPct?.let { "${it.roundToInt()}%" } ?: "—", "load")
                Stat(u.runtimeText() ?: "—", "runtime")
            }
            val (text, color) = when {
                u.stale -> "No recent reading" to Warn
                u.onBattery -> (if (u.lowBattery) "On battery · low" else "On battery") to Bad
                u.online -> "On mains power" to Good
                else -> "Unknown" to Warn
            }
            Row(verticalAlignment = Alignment.CenterVertically, modifier = Modifier.padding(top = 4.dp)) {
                Box(Modifier.size(8.dp).clip(CircleShape).background(color))
                Spacer(Modifier.width(8.dp))
                Text(text, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
        }
    }
}

@Composable
private fun Stat(value: String, label: String) {
    Column {
        Text(value, style = MaterialTheme.typography.titleLarge.merge(Tabular))
        Text(label, style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
    }
}

@Composable
private fun Tile(icon: ImageVector, title: String, modifier: Modifier, content: @Composable () -> Unit) {
    Surface(shape = RoundedCornerShape(22.dp), color = MaterialTheme.colorScheme.surfaceContainer, modifier = modifier) {
        Column(Modifier.padding(16.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Icon(icon, null, Modifier.size(18.dp), tint = MaterialTheme.colorScheme.primary)
                Spacer(Modifier.width(8.dp))
                Text(title, style = MaterialTheme.typography.labelLarge, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            content()
        }
    }
}

@Composable
private fun CoolerTile(
    device: io.github.palermostest25.rackpilot.ClimateDevice,
    zone: java.time.ZoneId,
    now: Instant,
    busy: Boolean,
    onCommand: (String) -> Unit,
    onOpenTimer: () -> Unit,
    onOpenRule: () -> Unit,
) {
    val isOn = device.on == true
    val statusText = when {
        !device.reachable -> "Unreachable"
        isOn -> "On"
        else -> "Off"
    }
    val statusColor = when {
        !device.reachable -> Bad
        isOn -> Good
        else -> MaterialTheme.colorScheme.onSurfaceVariant
    }
    val runUntil = instant(device.runUntil)
    val minUntil = instant(device.minOnUntil)
    val pauseUntil = instant(device.autoPausedUntil)
    val coolUntil = instant(device.minOffUntil)
    val timedActive = runUntil != null && runUntil.isAfter(now)
    val timerText = when {
        runUntil != null && runUntil.isAfter(now) -> Duration.between(now, runUntil).human()
        minUntil != null && minUntil.isAfter(now) -> Duration.between(now, minUntil).human()
        pauseUntil != null && pauseUntil.isAfter(now) -> Duration.between(now, pauseUntil).human()
        coolUntil != null && coolUntil.isAfter(now) -> Duration.between(now, coolUntil).human()
        else -> "Ready"
    }
    fun fmtT(v: Double) = if (v % 1.0 == 0.0) "${v.toInt()}" else "%.1f".format(v)
    val timerLabel = when {
        runUntil != null && runUntil.isAfter(now) -> "off at ${runUntil.clock(zone)}"
        minUntil != null && minUntil.isAfter(now) -> "min run left"
        pauseUntil != null && pauseUntil.isAfter(now) -> "auto paused"
        coolUntil != null && coolUntil.isAfter(now) -> "cooldown"
        else -> ">${fmtT(device.onAboveC)}° / ≤${fmtT(device.offAtOrBelowC)}°"
    }
    val modeTag = when {
        device.mode == "off" && pauseUntil != null && pauseUntil.isAfter(now) -> "Paused"
        timedActive -> "Timed run"
        device.mode == "on" && minUntil != null && minUntil.isAfter(now) -> "Manual on"
        else -> "Auto"
    }
    val autoLive = device.autoArmed && device.automationArmed
    val autoText = when {
        autoLive -> "Automatic: turns on above ${fmtT(device.onAboveC)} °C"
        device.autoArmed -> "Automatic: master switch off (>${fmtT(device.onAboveC)} °C)"
        else -> "Automatic: off"
    }
    fun fmtEnergy(wh: Double?): String = when {
        wh == null -> "—"
        wh >= 1000 -> "%.2f kWh".format(wh / 1000.0)
        else -> "${wh.roundToInt()} Wh"
    }

    Tile(Icons.Rounded.AcUnit, device.name, Modifier.fillMaxWidth()) {
        Row(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalAlignment = Alignment.CenterVertically, modifier = Modifier.fillMaxWidth()) {
            Text(
                statusText,
                style = MaterialTheme.typography.labelSmall,
                color = statusColor,
                modifier = Modifier.clip(CircleShape).background(statusColor.copy(alpha = 0.16f)).padding(horizontal = 8.dp, vertical = 3.dp),
            )
            Text(
                modeTag,
                style = MaterialTheme.typography.labelSmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.clip(CircleShape).background(MaterialTheme.colorScheme.surfaceContainerHigh).padding(horizontal = 8.dp, vertical = 3.dp),
            )
            if (device.model.isNotBlank()) {
                Text(device.model, style = MaterialTheme.typography.labelSmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            }
            Spacer(Modifier.weight(1f))
            if (device.canConfigure) {
                IconButton(onClick = onOpenRule, enabled = !busy, modifier = Modifier.size(32.dp)) {
                    Icon(Icons.Rounded.Tune, "Cooler rule settings", Modifier.size(18.dp))
                }
            }
        }
        Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
            Box(Modifier.size(7.dp).clip(CircleShape).background(if (autoLive) Good else if (device.autoArmed) Warn else MaterialTheme.colorScheme.onSurfaceVariant))
            Text(
                autoText,
                style = MaterialTheme.typography.labelMedium,
                color = if (autoLive) MaterialTheme.colorScheme.onSurface else MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
        if (device.health != "ok" && device.healthReason.isNotBlank()) {
            val warnColor = if (device.health == "critical") Bad else Warn
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
                Icon(Icons.Rounded.WarningAmber, null, Modifier.size(16.dp), tint = warnColor)
                Text(device.healthReason, style = MaterialTheme.typography.bodySmall, color = warnColor)
            }
        }
        Row(horizontalArrangement = Arrangement.spacedBy(18.dp), verticalAlignment = Alignment.Bottom, modifier = Modifier.padding(top = 2.dp)) {
            Stat(device.temperatureC?.let { "%.1f °C".format(it) } ?: "—", "rack air")
            Stat(device.powerW?.let { "${it.roundToInt()} W" } ?: "—", "power")
            Stat(timerText, timerLabel)
        }
        if (device.todayWh != null || device.monthWh != null) {
            Text(
                "Today ${fmtEnergy(device.todayWh)} · Month ${fmtEnergy(device.monthWh)}",
                style = MaterialTheme.typography.labelSmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
        if (device.reason.isNotBlank()) {
            Text(device.reason, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
        if (device.canControl) {
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp), modifier = Modifier.fillMaxWidth().padding(top = 4.dp)) {
                val isAuto = device.mode == "auto" && (pauseUntil == null || !pauseUntil.isAfter(now))
                CoolerCmdButton("On", active = device.reachable && isOn && device.mode == "on" && !timedActive, enabled = !busy, Modifier.weight(1f)) { onCommand("on") }
                CoolerCmdButton("Off", active = device.reachable && !isOn && device.mode == "off", enabled = !busy, Modifier.weight(1f)) { onCommand("off") }
                CoolerCmdButton("Auto", active = isAuto, enabled = !busy, Modifier.weight(1f)) { onCommand("auto") }
            }
            if (device.canRunTimer || device.canConfigure) {
                Row(horizontalArrangement = Arrangement.spacedBy(8.dp), modifier = Modifier.fillMaxWidth()) {
                    if (device.canRunTimer) {
                        FilledTonalButton(onClick = onOpenTimer, enabled = !busy, modifier = Modifier.weight(1f), shape = RoundedCornerShape(14.dp)) {
                            Icon(Icons.Rounded.Timer, null, Modifier.size(16.dp))
                            Spacer(Modifier.width(6.dp))
                            Text("Turn on for…")
                        }
                    }
                    if (device.canConfigure) {
                        FilledTonalButton(onClick = onOpenRule, enabled = !busy, modifier = Modifier.weight(1f), shape = RoundedCornerShape(14.dp)) {
                            Icon(Icons.Rounded.Tune, null, Modifier.size(16.dp))
                            Spacer(Modifier.width(6.dp))
                            Text("Rule")
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun CoolerCmdButton(label: String, active: Boolean, enabled: Boolean, modifier: Modifier, onClick: () -> Unit) {
    if (active) {
        Button(onClick = onClick, enabled = enabled, modifier = modifier, shape = RoundedCornerShape(14.dp)) {
            Text(label)
        }
    } else {
        FilledTonalButton(onClick = onClick, enabled = enabled, modifier = modifier, shape = RoundedCornerShape(14.dp)) {
            Text(label)
        }
    }
}

@Composable
private fun LastRun(status: Status) {
    val last = status.last ?: return
    val zone = status.zone()
    val ok = last.state == "completed"
    Tile(Icons.Rounded.History, "Last run", Modifier.fillMaxWidth()) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Box(Modifier.size(8.dp).clip(CircleShape).background(if (ok) Good else if (last.state == "cancelled") MaterialTheme.colorScheme.onSurfaceVariant else Bad))
            Spacer(Modifier.width(8.dp))
            Text(
                "${last.kind.replaceFirstChar { it.uppercase() }} ${last.state}" + (instant(last.finishedAt)?.let { " · ${it.day(zone).lowercase()} ${it.clock(zone)}" } ?: "") + if (last.dryRun) " · dry run" else "",
                style = MaterialTheme.typography.bodyMedium,
            )
        }
        if (last.summary.isNotBlank()) Text(last.summary, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
    }
}

@Composable
private fun ErrorNote(text: String) {
    Text(text, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall, modifier = Modifier.fillMaxWidth(), textAlign = TextAlign.Center)
}

fun stateColor(state: String) = when (state) {
    "on", "ready" -> Good
    "off" -> Color(0xFF8A93B5)
    "booting", "stopping" -> Warn
    else -> Bad
}
