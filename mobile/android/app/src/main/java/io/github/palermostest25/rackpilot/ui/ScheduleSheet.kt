package io.github.palermostest25.rackpilot.ui

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilterChip
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.SegmentedButton
import androidx.compose.material3.SegmentedButtonDefaults
import androidx.compose.material3.SingleChoiceSegmentedButtonRow
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TimePicker
import androidx.compose.material3.rememberTimePickerState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import io.github.palermostest25.rackpilot.Model
import io.github.palermostest25.rackpilot.Routine
import io.github.palermostest25.rackpilot.UiState

private fun parseHHMM(s: String, fallbackHour: Int): Pair<Int, Int> {
    val parts = s.split(":").mapNotNull { it.toIntOrNull() }
    return if (parts.size == 2) parts[0].coerceIn(0, 23) to parts[1].coerceIn(0, 59) else fallbackHour to 0
}

private fun formatHHMM(h: Int, m: Int): String = "%02d:%02d".format(h, m)

@OptIn(ExperimentalMaterial3Api::class, ExperimentalLayoutApi::class)
@Composable
fun ScheduleSheet(model: Model, ui: UiState, routine: Routine, onDismiss: () -> Unit) {
    var shutdownAt by remember(routine.id) { mutableStateOf(routine.shutdownAt.ifBlank { "23:00" }) }
    var startAt by remember(routine.id) { mutableStateOf(routine.startAt.ifBlank { "06:00" }) }
    var startEnabled by remember(routine.id) { mutableStateOf(routine.startEnabled) }
    var days by remember(routine.id) { mutableStateOf(routine.activeDays()) }
    var warningMin by remember(routine.id) { mutableIntStateOf(routine.warningMin) }
    var pickFor by remember { mutableStateOf<String?>(null) }

    val validationError = when {
        days.none { it } -> "Select at least one day."
        startEnabled && shutdownAt == startAt -> "Shutdown and wake-up times must differ."
        else -> null
    }
    val dirty = shutdownAt != routine.shutdownAt ||
        startAt != routine.startAt ||
        startEnabled != routine.startEnabled ||
        days != routine.activeDays() ||
        warningMin != routine.warningMin

    val dayOrder = listOf(1 to "Mon", 2 to "Tue", 3 to "Wed", 4 to "Thu", 5 to "Fri", 6 to "Sat", 0 to "Sun")
    val warningChoices = remember(routine.warningMin) {
        (listOf(0, 5, 10, 15, 30) + routine.warningMin).distinct().sorted()
    }

    ModalBottomSheet(onDismissRequest = onDismiss) {
        Column(
            Modifier.fillMaxWidth().verticalScroll(rememberScrollState()).padding(horizontal = 22.dp).navigationBarsPadding(),
            verticalArrangement = Arrangement.spacedBy(14.dp),
        ) {
            Text("Permanent schedule", style = MaterialTheme.typography.titleLarge)
            Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.SpaceBetween) {
                Column {
                    Text("Shut down at", style = MaterialTheme.typography.titleSmall)
                    Text(ui.status?.timezone ?: "", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
                OutlinedButton(onClick = { pickFor = "shutdown" }) { Text(shutdownAt, style = MaterialTheme.typography.titleMedium.merge(Tabular)) }
            }
            Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.SpaceBetween) {
                Text("Automatic wake-up", style = MaterialTheme.typography.titleSmall)
                Switch(checked = startEnabled, onCheckedChange = { startEnabled = it })
            }
            if (startEnabled) {
                Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.SpaceBetween) {
                    Text("Wake up at", style = MaterialTheme.typography.titleSmall)
                    OutlinedButton(onClick = { pickFor = "start" }) { Text(startAt, style = MaterialTheme.typography.titleMedium.merge(Tabular)) }
                }
            }
            Text("Days", style = MaterialTheme.typography.titleSmall)
            FlowRow(horizontalArrangement = Arrangement.spacedBy(6.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                dayOrder.forEach { (idx, label) ->
                    FilterChip(
                        selected = days[idx],
                        onClick = { days = days.toMutableList().also { it[idx] = !it[idx] } },
                        label = { Text(label) },
                    )
                }
            }
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                TextButton(onClick = { days = List(7) { true } }) { Text("Every day") }
                TextButton(onClick = { days = listOf(false, true, true, true, true, true, false) }) { Text("Weekdays") }
                TextButton(onClick = { days = listOf(true, false, false, false, false, false, true) }) { Text("Weekends") }
            }
            Text("Warning before shutdown", style = MaterialTheme.typography.titleSmall)
            SingleChoiceSegmentedButtonRow(Modifier.fillMaxWidth()) {
                warningChoices.forEachIndexed { i, m ->
                    SegmentedButton(
                        selected = warningMin == m,
                        onClick = { warningMin = m },
                        shape = SegmentedButtonDefaults.itemShape(i, warningChoices.size),
                    ) { Text(if (m == 0) "Off" else "${m}m", maxLines = 1) }
                }
            }
            if (validationError != null) {
                Text(validationError, color = MaterialTheme.colorScheme.error, style = MaterialTheme.typography.bodySmall)
            }
            Text(
                "Changes the permanent schedule for future nights. Targets and arming stay in RackPilot on the web.",
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Button(
                onClick = {
                    model.saveSchedule(shutdownAt, startAt, startEnabled, days, warningMin) { onDismiss() }
                },
                enabled = dirty && validationError == null && ui.busy == null,
                modifier = Modifier.fillMaxWidth().height(56.dp),
                shape = RoundedCornerShape(18.dp),
            ) { Text(if (ui.busy == "schedule") "Saving…" else "Save schedule") }
            Spacer(Modifier.height(12.dp))
        }
    }

    pickFor?.let { which ->
        val (h, m) = if (which == "shutdown") parseHHMM(shutdownAt, 23) else parseHHMM(startAt, 6)
        val state = rememberTimePickerState(h, m, is24Hour = true)
        AlertDialog(
            onDismissRequest = { pickFor = null },
            title = { Text(if (which == "shutdown") "Shut down at" else "Wake up at") },
            text = { TimePicker(state = state) },
            confirmButton = {
                TextButton(onClick = {
                    val value = formatHHMM(state.hour, state.minute)
                    if (which == "shutdown") shutdownAt = value else startAt = value
                    pickFor = null
                }) { Text("Set") }
            },
            dismissButton = { TextButton(onClick = { pickFor = null }) { Text("Cancel") } },
        )
    }
}
