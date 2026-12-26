package io.github.palermostest25.rackpilot.ui

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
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
import androidx.compose.material3.FilledTonalIconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableDoubleStateOf
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.unit.dp
import io.github.palermostest25.rackpilot.ClimateDevice
import io.github.palermostest25.rackpilot.Model
import io.github.palermostest25.rackpilot.UiState
import io.github.palermostest25.rackpilot.clock
import java.time.Instant
import java.time.ZoneId
import kotlin.math.abs
import kotlin.math.roundToInt

private fun fmtTemp(v: Double): String =
    if (v % 1.0 == 0.0) "${v.toInt()}" else "%.1f".format(v)

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun CoolerTimerSheet(
    device: ClimateDevice,
    zone: ZoneId,
    busy: Boolean,
    onDismiss: () -> Unit,
    onPick: (Int) -> Unit,
) {
    val hours = listOf(1, 2, 4, 8, 12, 24)
    val now = Instant.now()
    ModalBottomSheet(onDismissRequest = onDismiss) {
        Column(
            Modifier.fillMaxWidth().verticalScroll(rememberScrollState()).padding(horizontal = 22.dp).navigationBarsPadding(),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Text("Turn ${device.name} on for…", style = MaterialTheme.typography.titleLarge)
            Text(
                "Your chosen time replaces the normal minimum run. When it ends, ${device.name} turns off unless rack air is still above ${fmtTemp(device.onAboveC)} °C with automatic on.",
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            hours.forEach { h ->
                val end = now.plusSeconds(h * 3600L)
                Surface(
                    shape = RoundedCornerShape(16.dp),
                    color = MaterialTheme.colorScheme.surfaceContainerHigh,
                    modifier = Modifier.fillMaxWidth().clip(RoundedCornerShape(16.dp)).clickable(enabled = !busy) {
                        onPick(h * 3600)
                        onDismiss()
                    },
                ) {
                    Row(Modifier.padding(horizontal = 16.dp, vertical = 14.dp), verticalAlignment = Alignment.CenterVertically) {
                        Text(if (h == 1) "1 hour" else "$h hours", style = MaterialTheme.typography.titleMedium, modifier = Modifier.weight(1f))
                        Text("Turns off at ${end.clock(zone)}", style = MaterialTheme.typography.bodyMedium.merge(Tabular), color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                }
            }
            Spacer(Modifier.height(16.dp))
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun CoolerRuleSheet(
    model: Model,
    ui: UiState,
    device: ClimateDevice,
    onDismiss: () -> Unit,
) {
    var autoArmed by remember(device.id) { mutableStateOf(device.autoArmed) }
    var onAboveC by remember(device.id) { mutableDoubleStateOf(device.onAboveC) }
    var offAtOrBelowC by remember(device.id) { mutableDoubleStateOf(device.offAtOrBelowC) }
    var minOnHours by remember(device.id) { mutableIntStateOf(((device.minOnSec + 1800) / 3600).coerceIn(0, 24)) }
    var confirmAuto by remember { mutableStateOf(false) }

    val initialHours = ((device.minOnSec + 1800) / 3600).coerceIn(0, 24)
    val dirty = autoArmed != device.autoArmed ||
        abs(onAboveC - device.onAboveC) > 0.05 ||
        abs(offAtOrBelowC - device.offAtOrBelowC) > 0.05 ||
        minOnHours != initialHours

    fun commit() {
        model.saveClimateRule(device.id, device.name, onAboveC, offAtOrBelowC, minOnHours * 3600, autoArmed, onSuccess = onDismiss)
    }

    if (confirmAuto) {
        AlertDialog(
            onDismissRequest = { confirmAuto = false },
            title = { Text("Enable automatic cooling?") },
            text = { Text("${device.name} will turn on automatically when rack air rises above ${fmtTemp(onAboveC)} °C.") },
            confirmButton = {
                TextButton(onClick = { confirmAuto = false; commit() }) { Text("Enable automatic") }
            },
            dismissButton = {
                TextButton(onClick = { confirmAuto = false }) { Text("Cancel") }
            },
        )
    }

    ModalBottomSheet(onDismissRequest = onDismiss) {
        Column(
            Modifier.fillMaxWidth().verticalScroll(rememberScrollState()).padding(horizontal = 22.dp).navigationBarsPadding(),
            verticalArrangement = Arrangement.spacedBy(14.dp),
        ) {
            Text("${device.name} rule", style = MaterialTheme.typography.titleLarge)
            Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
                Column(Modifier.weight(1f)) {
                    Text("Automatic cooling", style = MaterialTheme.typography.titleSmall)
                    Text(
                        if (autoArmed) "Turns on above ${fmtTemp(onAboveC)} °C, stays on at least $minOnHours h, then turns off at or below ${fmtTemp(offAtOrBelowC)} °C."
                        else "Automatic control is off. Manual On, Off, and Timed run still work.",
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
                Switch(checked = autoArmed, onCheckedChange = { autoArmed = it })
            }
            if (autoArmed && !device.automationArmed) {
                Text(
                    "The controller's automation master switch is currently off, so automatic switching will wait until it is armed.",
                    style = MaterialTheme.typography.bodySmall,
                    color = Warn,
                )
            }

            CoolerStepper(
                label = "Turn on above",
                valueText = "${fmtTemp(onAboveC)} °C",
                canDec = onAboveC > 15.0,
                canInc = onAboveC < 50.0,
                onDec = {
                    onAboveC = ((onAboveC - 0.5) * 2).roundToInt() / 2.0
                    if (offAtOrBelowC > onAboveC - 0.5) offAtOrBelowC = onAboveC - 0.5
                },
                onInc = { onAboveC = ((onAboveC + 0.5) * 2).roundToInt() / 2.0 },
            )
            CoolerStepper(
                label = "Turn off at or below",
                valueText = "${fmtTemp(offAtOrBelowC)} °C",
                canDec = offAtOrBelowC > 10.0,
                canInc = offAtOrBelowC < onAboveC - 0.5,
                onDec = { offAtOrBelowC = ((offAtOrBelowC - 0.5) * 2).roundToInt() / 2.0 },
                onInc = { offAtOrBelowC = ((offAtOrBelowC + 0.5) * 2).roundToInt() / 2.0 },
            )
            CoolerStepper(
                label = "Minimum run time",
                valueText = if (minOnHours == 0) "None" else "$minOnHours h",
                canDec = minOnHours > 0,
                canInc = minOnHours < 24,
                onDec = { minOnHours-- },
                onInc = { minOnHours++ },
            )

            Button(
                onClick = {
                    if (autoArmed && !device.autoArmed) confirmAuto = true else commit()
                },
                enabled = dirty && ui.busy == null,
                modifier = Modifier.fillMaxWidth().height(52.dp),
                shape = RoundedCornerShape(16.dp),
            ) {
                Text(if (ui.busy?.startsWith("climate-rule") == true) "Saving…" else "Save rule")
            }
            Spacer(Modifier.height(16.dp))
        }
    }
}

@Composable
private fun CoolerStepper(
    label: String,
    valueText: String,
    canDec: Boolean,
    canInc: Boolean,
    onDec: () -> Unit,
    onInc: () -> Unit,
) {
    Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(10.dp)) {
        Column(Modifier.weight(1f)) {
            Text(label, style = MaterialTheme.typography.bodyMedium)
            Text(valueText, style = MaterialTheme.typography.titleMedium.merge(Tabular), color = MaterialTheme.colorScheme.primary)
        }
        FilledTonalIconButton(onClick = onDec, enabled = canDec) { Text("−") }
        FilledTonalIconButton(onClick = onInc, enabled = canInc) { Text("+") }
    }
}
