package io.github.palermostest25.rackpilot.ui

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
import androidx.compose.material3.Button
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilledTonalIconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.SegmentedButton
import androidx.compose.material3.SegmentedButtonDefaults
import androidx.compose.material3.SingleChoiceSegmentedButtonRow
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import io.github.palermostest25.rackpilot.Model
import io.github.palermostest25.rackpilot.OutageConfig
import io.github.palermostest25.rackpilot.UiState

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun OutageSheet(model: Model, ui: UiState, initial: OutageConfig, onDismiss: () -> Unit) {
    var cfg by remember(initial) { mutableStateOf(initial) }
    val dirty = cfg != initial
    val live = cfg.armed && (ui.status?.armed == true)
    val modes = remember(initial.recoveryMode) {
        buildList {
            add("previous" to "Auto restore")
            add("remain_off" to "Stay off")
            if (initial.recoveryMode == "list") add("list" to "Chosen list")
        }
    }

    val shutdownSummary = buildString {
        append(if (cfg.graceMin > 0) "Shuts down after ${cfg.graceMin} min on battery" else "Shuts down as soon as power drops")
        val early = buildList {
            if (cfg.minChargePct > 0) add("${cfg.minChargePct}% battery")
            if (cfg.minRuntimeMin > 0) add("${cfg.minRuntimeMin} min left")
        }
        if (early.isNotEmpty()) append(", or sooner if the UPS hits ${early.joinToString(" or ")}")
        append(".")
    }
    val recoverySummary = if (cfg.recoveryMode == "remain_off") {
        "Stays off until you turn it back on manually."
    } else {
        val waits = buildList {
            if (cfg.recoveryStableMin > 0) add("${cfg.recoveryStableMin} min of steady power")
            if (cfg.minRechargePct > 0) add("${cfg.minRechargePct}% battery")
        }
        if (waits.isEmpty()) "Turns the rack back on as soon as power returns."
        else "Waits for ${waits.joinToString(" and ")}, then turns the rack back on."
    }

    ModalBottomSheet(onDismissRequest = onDismiss) {
        Column(
            Modifier.fillMaxWidth().verticalScroll(rememberScrollState()).padding(horizontal = 22.dp).navigationBarsPadding(),
            verticalArrangement = Arrangement.spacedBy(14.dp),
        ) {
            Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.SpaceBetween) {
                Text(cfg.name.ifBlank { "Power outage" }, style = MaterialTheme.typography.titleLarge)
                Text(
                    if (live) "Armed" else if (cfg.armed) "Master off" else "Monitor only",
                    style = MaterialTheme.typography.labelMedium,
                    color = if (live) Good else Warn,
                )
            }
            Surface(shape = RoundedCornerShape(16.dp), color = MaterialTheme.colorScheme.surfaceContainerHigh) {
                Column(Modifier.fillMaxWidth().padding(14.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                    Text(shutdownSummary, style = MaterialTheme.typography.bodyMedium)
                    Text(recoverySummary, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
            }
            Text("When power goes out", style = MaterialTheme.typography.titleSmall)
            Text("Whichever limit is reached first starts a clean shutdown.", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
            StepRow(
                label = "Wait before shutting down",
                value = if (cfg.graceMin == 0) "Immediately" else "${cfg.graceMin} min",
                help = "Ignores brief power blips. Shuts down if power stays out this long.",
                canDec = cfg.graceMin > 0,
                canInc = cfg.graceMin < 120,
                onDec = { cfg = cfg.copy(graceMin = (cfg.graceMin - 1).coerceAtLeast(0)) },
                onInc = { cfg = cfg.copy(graceMin = (cfg.graceMin + 1).coerceAtMost(120)) },
            )
            StepRow(
                label = "Or if battery drops to",
                value = "${cfg.minChargePct}%",
                help = "Don't wait for the timer if the UPS charge reaches this level.",
                canDec = cfg.minChargePct > 0,
                canInc = cfg.minChargePct < 100,
                onDec = { cfg = cfg.copy(minChargePct = (cfg.minChargePct - 5).coerceAtLeast(0)) },
                onInc = { cfg = cfg.copy(minChargePct = (cfg.minChargePct + 5).coerceAtMost(100)) },
            )
            StepRow(
                label = "Or if runtime drops to",
                value = "${cfg.minRuntimeMin} min",
                help = "Shut down early if the UPS estimates less than this much time left.",
                canDec = cfg.minRuntimeMin > 0,
                canInc = cfg.minRuntimeMin < 1440,
                onDec = { cfg = cfg.copy(minRuntimeMin = (cfg.minRuntimeMin - 1).coerceAtLeast(0)) },
                onInc = { cfg = cfg.copy(minRuntimeMin = (cfg.minRuntimeMin + 1).coerceAtMost(1440)) },
            )
            Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.SpaceBetween) {
                Column(Modifier.weight(1f).padding(end = 12.dp)) {
                    Text("Cancel if power comes back", style = MaterialTheme.typography.bodyMedium)
                    Text("Stops the countdown if mains returns before shutdown starts.", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                }
                Switch(checked = cfg.cancelIfMainsReturns, onCheckedChange = { cfg = cfg.copy(cancelIfMainsReturns = it) })
            }

            Text("When power comes back", style = MaterialTheme.typography.titleSmall)
            if (initial.recoveryMode == "list") {
                SingleChoiceSegmentedButtonRow(Modifier.fillMaxWidth()) {
                    modes.forEachIndexed { i, (value, label) ->
                        SegmentedButton(
                            selected = cfg.recoveryMode == value,
                            onClick = { cfg = cfg.copy(recoveryMode = value) },
                            shape = SegmentedButtonDefaults.itemShape(i, modes.size),
                        ) { Text(label, maxLines = 1) }
                    }
                }
            } else {
                Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.SpaceBetween) {
                    Column(Modifier.weight(1f).padding(end = 12.dp)) {
                        Text("Turn back on automatically", style = MaterialTheme.typography.bodyMedium)
                        Text("Restarts everything that was running before the outage.", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
                    }
                    Switch(
                        checked = cfg.recoveryMode != "remain_off",
                        onCheckedChange = { cfg = cfg.copy(recoveryMode = if (it) "previous" else "remain_off") },
                    )
                }
            }
            if (cfg.recoveryMode != "remain_off") {
                StepRow(
                    label = "Wait for steady power",
                    value = "${cfg.recoveryStableMin} min",
                    help = "Makes sure mains power stays stable before starting the servers.",
                    canDec = cfg.recoveryStableMin > 0,
                    canInc = cfg.recoveryStableMin < 120,
                    onDec = { cfg = cfg.copy(recoveryStableMin = (cfg.recoveryStableMin - 1).coerceAtLeast(0)) },
                    onInc = { cfg = cfg.copy(recoveryStableMin = (cfg.recoveryStableMin + 1).coerceAtMost(120)) },
                )
                StepRow(
                    label = "Wait for battery charge",
                    value = "${cfg.minRechargePct}%",
                    help = "Ensures enough battery is left in case power drops again.",
                    canDec = cfg.minRechargePct > 0,
                    canInc = cfg.minRechargePct < 100,
                    onDec = { cfg = cfg.copy(minRechargePct = (cfg.minRechargePct - 5).coerceAtLeast(0)) },
                    onInc = { cfg = cfg.copy(minRechargePct = (cfg.minRechargePct + 5).coerceAtMost(100)) },
                )
            }
            Text(
                "Arming or disarming outage protection stays in RackPilot on the web.",
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Button(
                onClick = { model.saveOutage(cfg) { onDismiss() } },
                enabled = dirty && ui.busy == null,
                modifier = Modifier.fillMaxWidth().height(56.dp),
                shape = RoundedCornerShape(18.dp),
            ) { Text(if (ui.busy == "outage") "Saving…" else "Save outage settings") }
            Spacer(Modifier.height(12.dp))
        }
    }
}

@Composable
private fun StepRow(label: String, value: String, help: String, canDec: Boolean, canInc: Boolean, onDec: () -> Unit, onInc: () -> Unit) {
    Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.SpaceBetween) {
        Column(Modifier.weight(1f).padding(end = 12.dp)) {
            Row(horizontalArrangement = Arrangement.spacedBy(6.dp), verticalAlignment = Alignment.CenterVertically) {
                Text(label, style = MaterialTheme.typography.bodyMedium)
                Text(value, style = MaterialTheme.typography.titleSmall.merge(Tabular), color = MaterialTheme.colorScheme.primary)
            }
            Text(help, style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant)
        }
        Row(horizontalArrangement = Arrangement.spacedBy(6.dp)) {
            FilledTonalIconButton(onClick = onDec, enabled = canDec) { Text("−") }
            FilledTonalIconButton(onClick = onInc, enabled = canInc) { Text("+") }
        }
    }
}
