# Phone app

The RackPilot app for iPhone and Android shows tonight's routine and lets you change it from bed:

- **Hold to shut down now.** The rack shuts down one minute later (so the ntfy warning still goes out).
- **Change time.** Pick any time. Earlier than usual shuts down early, later than usual delays. The morning start stays at its usual time.
- **Skip tonight**, with **Undo** until the warning period starts.
- **Back to 23:00** (your usual time) after an early or delayed change.
- An **alert before shutdown** (default 10 minutes, set in the app) with **Delay 1 hour** and **Skip tonight** buttons.
- A note when the rack has gone to sleep, when it is back up, and when something needs attention.

ntfy notifications from RackPilot keep working as before. The app does not replace them.

## Install

Download from the [latest release](https://github.com/palermostest25/RackPilot/releases/latest):

- **Android:** `RackPilot-android.apk`. Open it on the phone and allow the install. Updates install over the top because every release is signed with the same key.
- **iPhone:** `RackPilot-ios-unsigned.ipa`. Apple requires every app to be signed. Sideload it with [AltStore](https://altstore.io) or [Sideloadly](https://sideloadly.io) and your Apple ID. A free Apple ID has to re-sign the app every 7 days, which AltStore does automatically. A paid developer account lasts a year.

## Pair

1. In RackPilot, set **Settings → Controller URL** to the address the phone uses, for example `https://pikvm.lan:8787`.
2. Open the **Simple** view and choose **Phone app → Pair a phone**. The code works once and expires in 10 minutes.
3. In the app, tap **Scan QR code**. You can also type the address and code. The app then shows the controller's certificate fingerprint. Compare it with the one under the code.

The QR code carries the SHA-256 of the controller's TLS certificate. The app trusts that exact certificate, so a self-signed controller works without installing a CA. If you replace the certificate, pair again.

## Security

- The phone gets a random token. RackPilot stores only its SHA-256 hash. The phone keeps it in the iOS Keychain or under an Android Keystore key.
- A paired phone can read the routine and move, delay or skip tonight's shutdown. It cannot arm, change settings, run other plans or see credentials.
- **Unpair** a phone in Simple view or **Settings → Phones**. It stops working immediately.
- The app talks to the controller directly on your network or VPN. There is no cloud service and no push server. Alerts are scheduled on the phone and refreshed in the background (Android: every 15 minutes; iPhone: when iOS allows background refresh, and every time you open the app).
