package io.github.palermostest25.rackpilot

import android.content.Context
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.util.Base64
import androidx.core.content.edit
import java.security.KeyStore
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

/** A paired controller. The token is encrypted with a key in the Android Keystore. */
data class Pairing(val url: String, val token: String, val pin: String?) {
    fun api() = Api(url, token, pin)
}

class Store(context: Context) {
    private val prefs = context.getSharedPreferences("rackpilot", Context.MODE_PRIVATE)

    var pairing: Pairing?
        get() {
            val url = prefs.getString("url", null) ?: return null
            val sealed = prefs.getString("token", null) ?: return null
            val token = runCatching { open(sealed) }.getOrNull() ?: return null
            return Pairing(url, token, prefs.getString("pin", null))
        }
        set(value) = prefs.edit {
            remove("status"); remove("alerted"); remove("result"); remove("blocked")
            if (value == null) {
                remove("url"); remove("token"); remove("pin")
            } else {
                putString("url", value.url)
                putString("token", seal(value.token))
                putString("pin", value.pin)
            }
        }

    /** Minutes before a shutdown to alert. 0 turns alerts off. */
    var leadMinutes: Int
        get() = prefs.getInt("lead", 10)
        set(v) = prefs.edit { putInt("lead", v) }

    /** Last status, so the app and alerts work from memory when offline. */
    var lastStatus: Status?
        get() = prefs.getString("status", null)?.let { runCatching { json.decodeFromString<Status>(it) }.getOrNull() }
        set(v) = prefs.edit { putString("status", v?.let { json.encodeToString(Status.serializer(), it) }) }

    /** The shutdown the last alert was for, so each one alerts once. */
    var alerted: String
        get() = prefs.getString("alerted", "") ?: ""
        set(v) = prefs.edit { putString("alerted", v) }

    /** The last job seen finishing, for result notifications. */
    var lastResult: String
        get() = prefs.getString("result", "") ?: ""
        set(v) = prefs.edit { putString("result", v) }

    var blocked: String
        get() = prefs.getString("blocked", "") ?: ""
        set(v) = prefs.edit { putString("blocked", v) }

    private fun key(): SecretKey {
        val ks = KeyStore.getInstance("AndroidKeyStore").apply { load(null) }
        (ks.getKey(ALIAS, null) as? SecretKey)?.let { return it }
        val gen = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, "AndroidKeyStore")
        gen.init(
            KeyGenParameterSpec.Builder(ALIAS, KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT)
                .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
                .setKeySize(256)
                .build()
        )
        return gen.generateKey()
    }

    private fun seal(plain: String): String {
        val c = Cipher.getInstance("AES/GCM/NoPadding").apply { init(Cipher.ENCRYPT_MODE, key()) }
        val out = c.iv + c.doFinal(plain.toByteArray())
        return Base64.encodeToString(out, Base64.NO_WRAP)
    }

    private fun open(sealed: String): String {
        val raw = Base64.decode(sealed, Base64.NO_WRAP)
        val c = Cipher.getInstance("AES/GCM/NoPadding")
        c.init(Cipher.DECRYPT_MODE, key(), GCMParameterSpec(128, raw, 0, 12))
        return String(c.doFinal(raw, 12, raw.size - 12))
    }

    private companion object {
        const val ALIAS = "rackpilot-token"
    }
}
