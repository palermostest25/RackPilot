package io.github.palermostest25.rackpilot.ui

import android.os.Build
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Typography
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.sp

val Indigo = Color(0xFF5B6CFF)
val Moon = Color(0xFFFFD27A)
val Good = Color(0xFF34C77B)
val Warn = Color(0xFFFFA43A)
val Bad = Color(0xFFFF5A5F)

private val Dark = darkColorScheme(
    primary = Color(0xFF8E9BFF),
    onPrimary = Color(0xFF0B1030),
    secondary = Moon,
    background = Color(0xFF0B0F1E),
    surface = Color(0xFF0B0F1E),
    surfaceContainer = Color(0xFF151A2E),
    surfaceContainerHigh = Color(0xFF1B2138),
    surfaceContainerHighest = Color(0xFF232A45),
    onSurface = Color(0xFFE9ECF8),
    onSurfaceVariant = Color(0xFFA3AAC6),
    outlineVariant = Color(0xFF2A3150),
    error = Bad,
)

private val Light = lightColorScheme(
    primary = Indigo,
    onPrimary = Color.White,
    secondary = Color(0xFFB7791F),
    background = Color(0xFFF4F6FB),
    surface = Color(0xFFF4F6FB),
    surfaceContainer = Color.White,
    surfaceContainerHigh = Color(0xFFEDEFF7),
    surfaceContainerHighest = Color(0xFFE4E7F2),
    onSurface = Color(0xFF12162B),
    onSurfaceVariant = Color(0xFF5C6380),
    outlineVariant = Color(0xFFDDE1EE),
    error = Color(0xFFD93A3F),
)

private val Type = Typography().run {
    copy(
        displayLarge = displayLarge.copy(fontWeight = FontWeight.SemiBold, letterSpacing = (-1.5).sp),
        displayMedium = displayMedium.copy(fontWeight = FontWeight.SemiBold, letterSpacing = (-1).sp),
        headlineSmall = headlineSmall.copy(fontWeight = FontWeight.SemiBold),
        titleLarge = titleLarge.copy(fontWeight = FontWeight.SemiBold),
        titleMedium = titleMedium.copy(fontWeight = FontWeight.SemiBold),
        labelLarge = labelLarge.copy(fontWeight = FontWeight.SemiBold),
    )
}

val Tabular = TextStyle(fontFeatureSettings = "tnum")

@Composable
fun RackPilotTheme(content: @Composable () -> Unit) {
    val dark = isSystemInDarkTheme()
    MaterialTheme(colorScheme = if (dark) Dark else Light, typography = Type, content = content)
}

/** Hero gradients: night, warning, working, asleep, morning, trouble. */
object Skies {
    val night = Brush.linearGradient(listOf(Color(0xFF2B3A8F), Color(0xFF151C4D), Color(0xFF0D1030)))
    val warning = Brush.linearGradient(listOf(Color(0xFFFF9A3D), Color(0xFFE0562E), Color(0xFF8E2C4E)))
    val working = Brush.linearGradient(listOf(Color(0xFF6A4BFF), Color(0xFF3A2A9C), Color(0xFF1A1450)))
    val asleep = Brush.linearGradient(listOf(Color(0xFF111735), Color(0xFF070A1A), Color(0xFF02030A)))
    val morning = Brush.linearGradient(listOf(Color(0xFFFFC371), Color(0xFFFF8E6E), Color(0xFF5A4FCF)))
    val trouble = Brush.linearGradient(listOf(Color(0xFFFF5A5F), Color(0xFFB0233A), Color(0xFF4A0E25)))
    val idle = Brush.linearGradient(listOf(Color(0xFF3A4566), Color(0xFF1E2540)))
}

val dynamicSupported = Build.VERSION.SDK_INT >= Build.VERSION_CODES.S
