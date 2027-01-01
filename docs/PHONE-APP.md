# Phone app

The RackPilot app for iPhone and Android shows tonight's routine and lets you change it from bed:

- **Hold to shut down now.** The rack shuts down one minute later (so the selected warning channel still fires).
- **Change time.** Pick any shutdown time. Earlier than usual shuts down early, later than usual delays.
- **Wake up early or change wake time.** While the rack is asleep, hold to wake it up immediately or pick an earlier/later wake-up time (and reset back to the usual morning start). You can also adjust tonight's wake-up time before going to bed.
- **Permanent schedule.** Edit the usual shutdown time, wake-up time, automatic wake toggle, days of the week, and warning lead right from the app.
- **Power outage settings.** Adjust auto-shutdown triggers on battery (grace wait, battery %, runtime, max time) and auto-recovery settings (auto-restore vs stay off, steady mains wait, battery recharge target) from the app.
- **Rack cooler.** See live cooler status, automatic-control state, rack air temperature, watts and energy totals, minimum-run or pause timers, start a timed run (`Turn on for…` 1, 2, 4, 8, 12, or 24 h), edit the cooling rule (automatic on/off, turn-on/off temperatures, minimum run time), and send `On`, `Off`, or `Auto` commands from the home screen.
- **Skip tonight**, with **Undo** until the warning period starts.
- **Back to 23:00** (your usual time) after an early or delayed change.
- An **alert before shutdown** (default 10 minutes, set in the app) with **Delay 1 hour** and **Skip tonight** buttons.
- A note when the rack has gone to sleep, when it is back up, and when something needs attention.

Choose where each alert goes in **Phone app → Notifications** (`App`, `ntfy`, or `Off`). By default, nightly reminders and completions move to the app once paired (avoiding double notifications), failures and UPS events stay on `ntfy`, and noisy progress/login chatter is off.

## Install

Download from the [latest release](https://github.com/palermostest25/RackPilot/releases/latest):

- **Android:** `RackPilot-android.apk`. Open it on the phone and allow the install. Updates install over the top because every release is signed with the same key.
- **iPhone:** `RackPilot-ios-unsigned.ipa`. Apple requires every app to be signed. Sideload it with [AltStore](https://altstore.io) or [Sideloadly](https://sideloadly.io) and your Apple ID. A free Apple ID has to re-sign the app every 7 days, which AltStore does automatically. A paid developer account lasts a year.

## Pair

1. In RackPilot, set **Settings → Controller URL** to the address the phone uses, for example `https://pikvm.lan:8787`.
2. Open **Phone app** in the menu (available in both Simple and Expert views) and click **Pair a phone**. The code works once and expires in 10 minutes.
3. If you opened RackPilot on the same phone, tap **Open in the RackPilot app** to pair directly. On a computer, tap **Scan QR code** in the app (or enter the address and code manually and verify the certificate fingerprint).

The QR code and pairing link carry the SHA-256 of the controller's TLS certificate. The app trusts that exact certificate, so a self-signed controller works without installing a CA. If you replace the certificate, pair again.

## When something goes wrong

If a shutdown or start stops partway, the main card says which hosts were left alone, which system held them up and why. RackPilot also sends one **Routine blocked or failed** alert to the destination you chose. The card closes by itself once the paired morning start has finished.

## Warnings before a shutdown

RackPilot checks the next scheduled shutdown two hours ahead (**Check before shutdown**) and every 10 minutes after that. ntfy gets one alert per problem and night, with the guest's name and ID, the reason, the hosts that would stay on and what to do. Backups and other tasks that usually end by themselves only count in the last 30 minutes. A problem that is still there at the last look sends one critical alert. After an incomplete night, the result of the morning start also goes to ntfy, even if routine results go to the app.

The home page in the web UI shows the same check, with a **Check now** button. Checking never turns anything off.

## Security

- The phone gets a random token. RackPilot stores only its SHA-256 hash. The phone keeps it in the iOS Keychain or under an Android Keystore key.
- A paired phone can read the routine, adjust tonight's shutdown or wake-up time (including waking an asleep rack early, subject to UPS outage and arming checks), update the permanent schedule times/days, adjust power outage shutdown/recovery timings, and view/control configured rack coolers (`on`/`off`/`auto`). It can close a finished run that needs attention. It cannot arm/disarm automation, change targets/outlets, run arbitrary plans or see credentials.
- **Unpair** a phone in **Phone app**. It stops working immediately.
- The app talks to the controller directly on your network or VPN. There is no cloud service and no push server. Alerts are scheduled on the phone and refreshed in the background (Android: every 15 minutes; iPhone: when iOS allows background refresh, and every time you open the app).
