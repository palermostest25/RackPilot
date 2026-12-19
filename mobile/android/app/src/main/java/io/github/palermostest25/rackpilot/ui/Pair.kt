package io.github.palermostest25.rackpilot.ui

import androidx.compose.animation.AnimatedVisibility
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.safeDrawing
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.windowInsetsPadding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.rounded.Bedtime
import androidx.compose.material.icons.rounded.QrCodeScanner
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.input.KeyboardCapitalization
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import com.google.mlkit.vision.barcode.common.Barcode
import com.google.mlkit.vision.codescanner.GmsBarcodeScannerOptions
import com.google.mlkit.vision.codescanner.GmsBarcodeScanning
import io.github.palermostest25.rackpilot.Model
import io.github.palermostest25.rackpilot.PairLink
import io.github.palermostest25.rackpilot.UiState

@Composable
fun PairScreen(model: Model, ui: UiState) {
    val context = LocalContext.current
    var manual by rememberSaveable { mutableStateOf(false) }
    var url by rememberSaveable { mutableStateOf("https://") }
    var code by rememberSaveable { mutableStateOf("") }
    var scanError by rememberSaveable { mutableStateOf<String?>(null) }
    val trust by model.trust.collectAsState()
    val busy = ui.busy == "pair"
    Box(Modifier.fillMaxSize().background(Skies.night)) {
        Column(
            Modifier.fillMaxSize().verticalScroll(rememberScrollState()).windowInsetsPadding(WindowInsets.safeDrawing).imePadding().padding(24.dp),
            verticalArrangement = Arrangement.spacedBy(18.dp),
            horizontalAlignment = Alignment.CenterHorizontally,
        ) {
            Spacer(Modifier.height(40.dp))
            Box(Modifier.size(96.dp).clip(CircleShape).background(Color.White.copy(alpha = 0.1f)), contentAlignment = Alignment.Center) {
                Icon(Icons.Rounded.Bedtime, null, tint = Moon, modifier = Modifier.size(52.dp))
            }
            Text("RackPilot", style = MaterialTheme.typography.displayMedium, color = Color.White)
            Text(
                "Put the rack to bed early, push tonight's shutdown back, or skip it, and get an alert before it happens.",
                color = Color.White.copy(alpha = 0.75f), textAlign = TextAlign.Center, style = MaterialTheme.typography.bodyLarge,
            )
            Spacer(Modifier.height(8.dp))
            Column(
                Modifier.fillMaxWidth().clip(RoundedCornerShape(24.dp)).background(Color.White.copy(alpha = 0.08f)).padding(20.dp),
                verticalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                Text("Pair this phone", style = MaterialTheme.typography.titleMedium, color = Color.White)
                Step(1, "Open RackPilot on your computer.")
                Step(2, "In the Simple view, find Phone app and choose Pair a phone.")
                Step(3, "Scan the QR code it shows.")
            }
            Button(
                onClick = {
                    scanError = null
                    val options = GmsBarcodeScannerOptions.Builder().setBarcodeFormats(Barcode.FORMAT_QR_CODE).enableAutoZoom().build()
                    GmsBarcodeScanning.getClient(context, options).startScan()
                        .addOnSuccessListener { b ->
                            val link = b.rawValue?.let { PairLink.parse(it) }
                            if (link == null) scanError = "That isn't a RackPilot pairing code." else model.pair(link)
                        }
                        .addOnFailureListener { scanError = "The scanner isn't available. Enter the code instead." }
                },
                enabled = !busy,
                modifier = Modifier.fillMaxWidth().height(58.dp),
                shape = RoundedCornerShape(18.dp),
            ) {
                Icon(Icons.Rounded.QrCodeScanner, null)
                Spacer(Modifier.width(10.dp))
                Text(if (busy) "Pairing…" else "Scan QR code")
            }
            TextButton(onClick = { manual = !manual }) { Text(if (manual) "Hide manual entry" else "Enter the code instead", color = Color.White) }
            AnimatedVisibility(manual) {
                Column(verticalArrangement = Arrangement.spacedBy(12.dp)) {
                    OutlinedTextField(
                        value = url, onValueChange = { url = it.trim() }, singleLine = true, label = { Text("Controller URL") },
                        placeholder = { Text("https://rackpilot.local:8787") },
                        keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri),
                        modifier = Modifier.fillMaxWidth(), colors = fieldColors(),
                    )
                    OutlinedTextField(
                        value = code, onValueChange = { code = it.uppercase().take(9) }, singleLine = true, label = { Text("Pairing code") },
                        placeholder = { Text("ABCD-EFGH") },
                        keyboardOptions = KeyboardOptions(capitalization = KeyboardCapitalization.Characters),
                        modifier = Modifier.fillMaxWidth(), colors = fieldColors(),
                    )
                    Button(
                        onClick = { model.pair(PairLink(url.trimEnd('/'), code, null)) },
                        enabled = !busy && code.replace("-", "").length == 8 && (url.startsWith("https://") || url.startsWith("http://")) && url.length > 9,
                        modifier = Modifier.fillMaxWidth().height(54.dp), shape = RoundedCornerShape(18.dp),
                    ) { Text("Pair") }
                }
            }
            (scanError ?: ui.error)?.let { Text(it, color = Color(0xFFFFB4B4), textAlign = TextAlign.Center) }
        }
    }
    trust?.let { t ->
        AlertDialog(
            onDismissRequest = { model.trust.value = null },
            title = { Text("Trust this controller?") },
            text = {
                Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    Text("It uses its own certificate. Check that this matches the fingerprint shown under the pairing code in RackPilot:")
                    Text(t.fingerprint.take(16).chunked(4).joinToString(" "), fontFamily = FontFamily.Monospace, style = MaterialTheme.typography.titleMedium)
                }
            },
            confirmButton = { TextButton(onClick = { model.pair(t.link, trusted = true) }) { Text("Trust and pair") } },
            dismissButton = { TextButton(onClick = { model.trust.value = null }) { Text("Cancel") } },
        )
    }
}

@Composable
private fun Step(n: Int, text: String) {
    Row(verticalAlignment = Alignment.Top) {
        Box(Modifier.size(24.dp).clip(CircleShape).background(Color.White.copy(alpha = 0.16f)), contentAlignment = Alignment.Center) {
            Text("$n", color = Color.White, style = MaterialTheme.typography.labelMedium)
        }
        Spacer(Modifier.width(12.dp))
        Text(text, color = Color.White.copy(alpha = 0.85f), style = MaterialTheme.typography.bodyMedium)
    }
}

@Composable
private fun fieldColors() = androidx.compose.material3.OutlinedTextFieldDefaults.colors(
    focusedTextColor = Color.White, unfocusedTextColor = Color.White,
    focusedLabelColor = Color.White, unfocusedLabelColor = Color.White.copy(alpha = 0.7f),
    focusedBorderColor = Color.White, unfocusedBorderColor = Color.White.copy(alpha = 0.35f),
    cursorColor = Color.White, focusedPlaceholderColor = Color.White.copy(alpha = 0.4f), unfocusedPlaceholderColor = Color.White.copy(alpha = 0.4f),
)
