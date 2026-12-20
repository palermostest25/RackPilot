package io.github.palermostest25.rackpilot.ui

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Button
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Text
import androidx.compose.material3.TimePicker
import androidx.compose.material3.SheetValue
import androidx.compose.material3.rememberBottomSheetState
import androidx.compose.material3.rememberTimePickerState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import io.github.palermostest25.rackpilot.Hero
import io.github.palermostest25.rackpilot.Status
import io.github.palermostest25.rackpilot.clock
import io.github.palermostest25.rackpilot.day
import io.github.palermostest25.rackpilot.human
import io.github.palermostest25.rackpilot.zone
import java.time.Duration
import java.time.Instant
import java.time.LocalTime
import java.time.ZoneId

/** The picked wall-clock time as the next instant after now (in the controller's zone). */
fun nextAt(time: LocalTime, zone: ZoneId, now: Instant = Instant.now()): Instant {
    val today = now.atZone(zone).toLocalDate()
    var at = today.atTime(time).atZone(zone).toInstant()
    if (at.isBefore(now.minusSeconds(60))) at = today.plusDays(1).atTime(time).atZone(zone).toInstant()
    return at
}

@OptIn(ExperimentalMaterial3Api::class, ExperimentalLayoutApi::class)
@Composable
fun TimeSheet(status: Status, hero: Hero.Scheduled, onDismiss: () -> Unit, onSet: (Instant, String) -> Unit) {
    val zone = status.zone()
    val start = hero.at.atZone(zone).toLocalTime()
    val picker = rememberTimePickerState(start.hour, start.minute, is24Hour = true)
    var chip by remember { mutableStateOf<Int?>(null) }
    val now = rememberNow()
    val sheet = rememberBottomSheetState(SheetValue.Hidden, setOf(SheetValue.Hidden, SheetValue.Expanded))
    LaunchedEffect(picker.hour, picker.minute) {
        if (chip != null && hero.at.plus(Duration.ofMinutes(chip!!.toLong())).atZone(zone).toLocalTime().let { it.hour != picker.hour || it.minute != picker.minute }) chip = null
    }
    val time = LocalTime.of(picker.hour, picker.minute)
    // Keep relative choices on the actual occurrence, even after a skipped day.
    val picked = chip?.let { hero.at.plus(Duration.ofMinutes(it.toLong())) }
        ?: if (time == start.withSecond(0).withNano(0)) hero.at else nextAt(time, zone, now)
    val planned = hero.planned ?: hero.at
    val diff = Duration.between(planned, picked)
    ModalBottomSheet(onDismissRequest = onDismiss, sheetState = sheet) {
        Column(
            Modifier.fillMaxWidth().padding(horizontal = 22.dp).navigationBarsPadding(),
            verticalArrangement = Arrangement.spacedBy(14.dp),
            horizontalAlignment = Alignment.CenterHorizontally,
        ) {
            Text("Shut down at", style = MaterialTheme.typography.titleLarge)
            FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp, Alignment.CenterHorizontally), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                listOf(-120, -60, -30, 30, 60, 120).forEach { m ->
                    FilterChip(
                        selected = chip == m,
                        onClick = {
                            chip = m
                            val t = hero.at.plus(Duration.ofMinutes(m.toLong())).atZone(zone).toLocalTime()
                            picker.hour = t.hour
                            picker.minute = t.minute
                        },
                        label = { Text((if (m < 0) "−" else "+") + Duration.ofMinutes(kotlin.math.abs(m).toLong()).human()) },
                    )
                }
            }
            TimePicker(state = picker)
            val note = when {
                !picked.isAfter(now) -> "That time has passed"
                diff.isNegative -> "${diff.abs().human()} earlier than usual · in ${Duration.between(now, picked).human()}"
                diff.isZero -> "The usual time"
                else -> "${diff.human()} later than usual"
            }
            Text("${picked.day(zone, now)} · $note", color = MaterialTheme.colorScheme.onSurfaceVariant, style = MaterialTheme.typography.bodyMedium)
            hero.wake?.let { Text(if (!picked.isBefore(it)) "Choose a time before wake-up" else "Still wakes at ${it.clock(zone)}", color = MaterialTheme.colorScheme.onSurfaceVariant, style = MaterialTheme.typography.bodySmall) }
            Button(
                onClick = { onSet(picked, "Shutdown set for ${picked.clock(zone)}") },
                enabled = picked.isAfter(now) && picked != hero.at && (hero.wake == null || picked.isBefore(hero.wake)),
                modifier = Modifier.fillMaxWidth().height(56.dp),
                shape = RoundedCornerShape(18.dp),
            ) { Text("Shut down at ${picked.clock(zone)}") }
        }
    }
}

/** Picks a new wake-up time for tonight / this morning (earlier or later than usual). */
@OptIn(ExperimentalMaterial3Api::class, ExperimentalLayoutApi::class)
@Composable
fun WakeSheet(
    status: Status,
    at: Instant,
    planned: Instant,
    after: Instant?,
    onDismiss: () -> Unit,
    onSet: (Instant, String) -> Unit,
    onReset: (() -> Unit)? = null,
) {
    val zone = status.zone()
    val start = at.atZone(zone).toLocalTime()
    val picker = rememberTimePickerState(start.hour, start.minute, is24Hour = true)
    var chip by remember { mutableStateOf<Int?>(null) }
    val now = rememberNow()
    val sheet = rememberBottomSheetState(SheetValue.Hidden, setOf(SheetValue.Hidden, SheetValue.Expanded))
    LaunchedEffect(picker.hour, picker.minute) {
        if (chip != null && at.plus(Duration.ofMinutes(chip!!.toLong())).atZone(zone).toLocalTime().let { it.hour != picker.hour || it.minute != picker.minute }) chip = null
    }
    val time = LocalTime.of(picker.hour, picker.minute)
    val picked = chip?.let { at.plus(Duration.ofMinutes(it.toLong())) }
        ?: if (time == start.withSecond(0).withNano(0)) at else {
            val baseDay = planned.atZone(zone).toLocalDate()
            listOf(baseDay.minusDays(1), baseDay, baseDay.plusDays(1))
                .map { it.atTime(time).atZone(zone).toInstant() }
                .minBy { Duration.between(planned, it).abs() }
        }
    val diff = Duration.between(planned, picked)
    val tooSoon = after != null && !picked.isAfter(after)
    val tooFar = diff.abs().toMinutes() > 12 * 60
    ModalBottomSheet(onDismissRequest = onDismiss, sheetState = sheet) {
        Column(
            Modifier.fillMaxWidth().padding(horizontal = 22.dp).navigationBarsPadding(),
            verticalArrangement = Arrangement.spacedBy(14.dp),
            horizontalAlignment = Alignment.CenterHorizontally,
        ) {
            Text("Wake up at", style = MaterialTheme.typography.titleLarge)
            FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp, Alignment.CenterHorizontally), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                listOf(-120, -60, -30, 30, 60, 120).forEach { m ->
                    FilterChip(
                        selected = chip == m,
                        onClick = {
                            chip = m
                            val t = at.plus(Duration.ofMinutes(m.toLong())).atZone(zone).toLocalTime()
                            picker.hour = t.hour
                            picker.minute = t.minute
                        },
                        label = { Text((if (m < 0) "−" else "+") + Duration.ofMinutes(kotlin.math.abs(m).toLong()).human()) },
                    )
                }
            }
            TimePicker(state = picker)
            val note = when {
                !picked.isAfter(now) -> "That time has passed"
                tooSoon -> "Choose a time after shutdown"
                tooFar -> "Within 12 hours of the usual wake time"
                diff.isNegative -> "${diff.abs().human()} earlier than usual · in ${Duration.between(now, picked).human()}"
                diff.isZero -> "The usual wake time"
                else -> "${diff.human()} later than usual"
            }
            Text("${picked.day(zone, now)} · $note", color = MaterialTheme.colorScheme.onSurfaceVariant, style = MaterialTheme.typography.bodyMedium)
            Button(
                onClick = { onSet(picked, "Wake-up set for ${picked.clock(zone)}") },
                enabled = picked.isAfter(now) && !tooSoon && !tooFar && Duration.between(at, picked).abs().seconds >= 60,
                modifier = Modifier.fillMaxWidth().height(56.dp),
                shape = RoundedCornerShape(18.dp),
            ) { Text("Wake at ${picked.clock(zone)}") }
            if (onReset != null && Duration.between(planned, at).abs().seconds >= 60) {
                androidx.compose.material3.OutlinedButton(
                    onClick = onReset,
                    modifier = Modifier.fillMaxWidth().height(48.dp),
                    shape = RoundedCornerShape(18.dp),
                ) { Text("Back to usual ${planned.clock(zone)}") }
            }
        }
    }
}
