package io.github.palermostest25.rackpilot.ui

import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import android.Manifest
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import android.provider.Settings
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Lock
import androidx.compose.material.icons.rounded.LockOpen
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.SegmentedButton
import androidx.compose.material3.SegmentedButtonDefaults
import androidx.compose.material3.SingleChoiceSegmentedButtonRow
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.dp
import androidx.core.content.ContextCompat
import io.github.palermostest25.rackpilot.Alerts
import io.github.palermostest25.rackpilot.Model
import io.github.palermostest25.rackpilot.UiState

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun SettingsSheet(model: Model, ui: UiState, onDismiss: () -> Unit) {
    val context = LocalContext.current
    var lead by remember { mutableIntStateOf(model.lead) }
    var confirm by remember { mutableStateOf(false) }
    var showSchedule by remember { mutableStateOf(false) }
    var showOutage by remember { mutableStateOf(false) }
    var notifOk by remember {
        mutableStateOf(Build.VERSION.SDK_INT < 33 || ContextCompat.checkSelfPermission(context, Manifest.permission.POST_NOTIFICATIONS) == PackageManager.PERMISSION_GRANTED)
    }
    val ask = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) { notifOk = it }
    ModalBottomSheet(onDismissRequest = onDismiss) {
        Column(Modifier.fillMaxWidth().verticalScroll(rememberScrollState()).padding(horizontal = 22.dp).navigationBarsPadding(), verticalArrangement = Arrangement.spacedBy(14.dp)) {
            Text("Settings", style = MaterialTheme.typography.titleLarge)
            val routine = ui.status?.routine
            val outage = ui.status?.outage?.takeIf { it.id.isNotBlank() }
            if ((routine != null && routine.id.isNotBlank()) || outage != null) {
                Text("Routine", style = MaterialTheme.typography.titleSmall)
                if (routine != null && routine.id.isNotBlank()) {
                    OutlinedButton(onClick = { showSchedule = true }, modifier = Modifier.fillMaxWidth()) {
                        Text(
                            "Permanent schedule · " +
                                (if (routine.startEnabled) "${routine.shutdownAt}–${routine.startAt}" else routine.shutdownAt) +
                                " (${routine.daysSummary()})",
                        )
                    }
                }
                if (outage != null) {
                    OutlinedButton(onClick = { showOutage = true }, modifier = Modifier.fillMaxWidth()) {
                        Text("Power outage · ${outage.summary()}")
                    }
                }
            }
            Text("Routed to this app", style = MaterialTheme.typography.titleSmall)
            Text(ui.status?.alerts?.description() ?: "Waiting for controller", style = MaterialTheme.typography.bodyMedium)
            Text("An admin can change routing in Phone app → Notifications on the controller. This phone only controls warning timing.", style = MaterialTheme.typography.bodySmall)
            Text("Alert before shutdown", style = MaterialTheme.typography.titleSmall)
            val options = listOf(0 to "Off", 5 to "5 min", 10 to "10 min", 15 to "15 min", 30 to "30 min")
            SingleChoiceSegmentedButtonRow(Modifier.fillMaxWidth()) {
                options.forEachIndexed { i, (m, label) ->
                    SegmentedButton(
                        selected = lead == m,
                        onClick = { lead = m; model.lead = m },
                        shape = SegmentedButtonDefaults.itemShape(i, options.size),
                    ) { Text(label, maxLines = 1) }
                }
            }
            Text(
                "When routed here, warnings include Delay and Skip. Off mutes only these warnings.",
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            if (!notifOk && Build.VERSION.SDK_INT >= 33) {
                OutlinedButton(onClick = { ask.launch(Manifest.permission.POST_NOTIFICATIONS) }, modifier = Modifier.fillMaxWidth()) { Text("Allow notifications") }
            }
            if (!Alerts.canExact(context) && Build.VERSION.SDK_INT >= 31) {
                OutlinedButton(
                    onClick = { context.startActivity(Intent(Settings.ACTION_REQUEST_SCHEDULE_EXACT_ALARM, Uri.parse("package:" + context.packageName))) },
                    modifier = Modifier.fillMaxWidth(),
                ) { Text("Allow on-time alerts") }
            }
            Text("Controller", style = MaterialTheme.typography.titleSmall)
            Row(verticalAlignment = Alignment.CenterVertically) {
                Icon(if (ui.url.startsWith("https") ) Icons.Rounded.Lock else Icons.Rounded.LockOpen, null, Modifier.padding(end = 10.dp))
                Column {
                    Text(ui.url, style = MaterialTheme.typography.bodyMedium)
                    Text(
                        when {
                            !ui.url.startsWith("https") -> "Not encrypted"
                            ui.pinned -> "Encrypted · certificate pinned at pairing"
                            else -> "Encrypted · trusted certificate"
                        },
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            }
            ui.status?.version?.let { Text("RackPilot $it · ${ui.status.timezone}", style = MaterialTheme.typography.bodySmall, color = MaterialTheme.colorScheme.onSurfaceVariant) }
            TextButton(onClick = { confirm = true }, modifier = Modifier.fillMaxWidth()) { Text("Unpair this phone", color = MaterialTheme.colorScheme.error) }
            Spacer(Modifier.height(12.dp).width(1.dp))
        }
    }
    if (showSchedule) {
        ui.status?.routine?.takeIf { it.id.isNotBlank() }?.let { routine ->
            ScheduleSheet(model, ui, routine, onDismiss = { showSchedule = false })
        }
    }
    if (showOutage) {
        ui.status?.outage?.takeIf { it.id.isNotBlank() }?.let { outage ->
            OutageSheet(model, ui, outage, onDismiss = { showOutage = false })
        }
    }
    if (confirm) {
        AlertDialog(
            onDismissRequest = { confirm = false },
            title = { Text("Unpair this phone?") },
            text = { Text("It stops alerts and can no longer change the routine. You can pair again any time.") },
            confirmButton = { TextButton(onClick = { confirm = false; onDismiss(); model.unpair() }) { Text("Unpair", color = MaterialTheme.colorScheme.error) } },
            dismissButton = { TextButton(onClick = { confirm = false }) { Text("Cancel") } },
        )
    }
}
