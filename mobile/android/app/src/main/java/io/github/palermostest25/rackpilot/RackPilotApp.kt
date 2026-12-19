package io.github.palermostest25.rackpilot

import android.app.Application

class RackPilotApp : Application() {
    override fun onCreate() {
        super.onCreate()
        Alerts.channels(this)
        if (Store(this).pairing != null) Alerts.startBackground(this)
    }
}
