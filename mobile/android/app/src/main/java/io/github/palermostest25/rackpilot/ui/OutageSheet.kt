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
            Text("Auto shut down on battery", style = MaterialTheme.typography.titleSmall)
            StepRow("Wait before shutdown", "${cfg.graceMin} min", cfg.graceMin > 0, cfg.graceMin < 120,
                onDec = { cfg = cfg.copy(graceMin = (cfg.graceMin - 1).coerceAtLeast(0)) },
                onInc = { cfg = cfg.copy(graceMin = (cfg.graceMin + 1).coerceAtMost(120)) })
            StepRow("Shut down below battery", "${cfg.minChargePct}%", cfg.minChargePct > 0, cfg.minChargePct < 100,
                onDec = { cfg = cfg.copy(minChargePct = (cfg.minChargePct - 5).coerceAtLeast(0)) },
                onInc = { cfg = cfg.copy(minChargePct = (cfg.minChargePct + 5).coerceAtMost(100)) })
            StepRow("Shut down below runtime", "${cfg.minRuntimeMin} min", cfg.minRuntimeMin > 0, cfg.minRuntimeMin < 1440,
                onDec = { cfg = cfg.copy(minRuntimeMin = (cfg.minRuntimeMin - 1).coerceAtLeast(0)) },
                onInc = { cfg = cfg.copy(minRuntimeMin = (cfg.minRuntimeMin + 1).coerceAtMost(1440)) })
            StepRow("Max time on battery", if (cfg.maxOutageMin == 0) "Off" else "${cfg.maxOutageMin} min", cfg.maxOutageMin > 0, cfg.maxOutageMin < 1440,
                onDec = { cfg = cfg.copy(maxOutageMin = (cfg.maxOutageMin - 1).coerceAtLeast(0)) },
                onInc = { cfg = cfg.copy(maxOutageMin = (cfg.maxOutageMin + 1).coerceAtMost(1440)) })
            Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.SpaceBetween) {
                Text("Cancel if power returns", style = MaterialTheme.typography.bodyMedium)
                Switch(checked = cfg.cancelIfMainsReturns, onCheckedChange = { cfg = cfg.copy(cancelIfMainsReturns = it) })
            }

            Text("Auto turn back on", style = MaterialTheme.typography.titleSmall)
            SingleChoiceSegmentedButtonRow(Modifier.fillMaxWidth()) {
                modes.forEachIndexed { i, (value, label) ->
                    SegmentedButton(
                        selected = cfg.recoveryMode == value,
                        onClick = { cfg = cfg.copy(recoveryMode = value) },
                        shape = SegmentedButtonDefaults.itemShape(i, modes.size),
                    ) { Text(label, maxLines = 1) }
                }
            }
            if (cfg.recoveryMode != "remain_off") {
                StepRow("Wait for steady mains", "${cfg.recoveryStableMin} min", cfg.recoveryStableMin > 0, cfg.recoveryStableMin < 120,
                    onDec = { cfg = cfg.copy(recoveryStableMin = (cfg.recoveryStableMin - 1).coerceAtLeast(0)) },
                    onInc = { cfg = cfg.copy(recoveryStableMin = (cfg.recoveryStableMin + 1).coerceAtMost(120)) })
                StepRow("Wait until battery reaches", "${cfg.minRechargePct}%", cfg.minRechargePct > 0, cfg.minRechargePct < 100,
                    onDec = { cfg = cfg.copy(minRechargePct = (cfg.minRechargePct - 5).coerceAtLeast(0)) },
                    onInc = { cfg = cfg.copy(minRechargePct = (cfg.minRechargePct + 5).coerceAtMost(100)) })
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
private fun StepRow(label: String, value: String, canDec: Boolean, canInc: Boolean, onDec: () -> Unit, onInc: () -> Unit) {
    Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.SpaceBetween) {
        Column(Modifier.weight(1f)) {
            Text(label, style = MaterialTheme.typography.bodyMedium)
            Text(value, style = MaterialTheme.typography.titleSmall.merge(Tabular), color = MaterialTheme.colorScheme.primary)
        }
        Row(horizontalArrangement = Arrangement.spacedBy(6.dp)) {
            FilledTonalIconButton(onClick = onDec, enabled = canDec) { Text("−") }
            FilledTonalIconButton(onClick = onInc, enabled = canInc) { Text("+") }
        }
    }
}
