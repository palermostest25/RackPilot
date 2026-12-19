import BackgroundTasks
import Foundation
import UserNotifications

/// Shutdown alerts are local notifications scheduled from the latest status,
/// refreshed whenever the app runs and by background refresh. No push service.
enum Alerts {
    static let refreshTask = "io.github.palermostest25.rackpilot.refresh"
    static let category = "SHUTDOWN"
    static let delayAction = "DELAY"
    static let skipAction = "SKIP"
    private static let warnID = "shutdown-warning"

    static func registerCategories() {
        let delay = UNNotificationAction(identifier: delayAction, title: "Delay 1 hour", options: [])
        let skip = UNNotificationAction(identifier: skipAction, title: "Skip tonight", options: [.destructive])
        UNUserNotificationCenter.current().setNotificationCategories([
            UNNotificationCategory(identifier: category, actions: [delay, skip], intentIdentifiers: [], options: []),
        ])
    }

    static func requestPermission() async -> Bool {
        (try? await UNUserNotificationCenter.current().requestAuthorization(options: [.alert, .sound, .badge])) ?? false
    }

    /// Replaces the pending alert with one for the status's next shutdown.
    static func schedule(_ status: Status) {
        let center = UNUserNotificationCenter.current()
        center.removePendingNotificationRequests(withIdentifiers: [warnID])
        let lead = Store.leadMinutes
        guard lead > 0, case let .scheduled(key, at, _, wake, _, dryRun) = status.hero else { return }
        let fire = at.addingTimeInterval(-Double(lead) * 60)
        let zone = status.zone
        let c = UNMutableNotificationContent()
        c.title = "Rack shuts down at \(at.clock(zone))"
        var body = "In \(lead) minutes."
        if let wake { body += " Wakes at \(wake.clock(zone))." }
        if dryRun { body += " Dry run: nothing powers off." }
        c.body = body
        c.sound = .default
        c.categoryIdentifier = category
        c.interruptionLevel = .timeSensitive
        c.userInfo = ["key": key]
        let wait = fire.timeIntervalSinceNow
        if wait <= 0 {
            // Already inside the alert window: alert now unless it has passed.
            guard at.timeIntervalSinceNow > 30 else { return }
            c.body = "In \(human(at.timeIntervalSinceNow))." + (wake.map { " Wakes at \($0.clock(zone))." } ?? "")
            let tag = key + "@\(Int(at.timeIntervalSince1970))"
            guard UserDefaults.standard.string(forKey: "alerted") != tag else { return }
            UserDefaults.standard.set(tag, forKey: "alerted")
            center.add(UNNotificationRequest(identifier: warnID, content: c, trigger: nil))
            return
        }
        center.add(UNNotificationRequest(identifier: warnID, content: c, trigger: UNTimeIntervalNotificationTrigger(timeInterval: wait, repeats: false)))
    }

    static func post(_ title: String, _ body: String, id: String = "result") {
        let c = UNMutableNotificationContent()
        c.title = title
        c.body = body
        c.sound = .default
        UNUserNotificationCenter.current().add(UNNotificationRequest(identifier: id, content: c, trigger: nil))
    }

    /// Fetch, remember, reschedule and report finished nights.
    @discardableResult
    static func sync() async -> Status? {
        guard let p = Store.pairing else { return nil }
        do {
            let s = try await p.api.status()
            Store.lastStatus = s
            schedule(s)
            report(s)
            return s
        } catch let e as APIError where e.unauthorized {
            Store.pairing = nil
            UNUserNotificationCenter.current().removeAllPendingNotificationRequests()
            return nil
        } catch {
            return nil
        }
    }

    private static func report(_ s: Status) {
        guard let last = s.last else { return }
        let tag = last.id + ":" + last.state
        let first = Store.lastResult.isEmpty
        guard tag != Store.lastResult else { return }
        Store.lastResult = tag
        if first || (last.dryRun ?? false) { return }
        let zone = s.zone
        switch (last.kind, last.state) {
        case ("shutdown", "completed"):
            post("Rack is asleep", "Everything shut down cleanly." + (parseTime(s.asleep?.wakeAt).map { " Wakes at \($0.clock(zone))." } ?? ""))
        case ("startup", "completed"):
            post("Rack is back up", "Hosts started. \(s.guests?.running ?? 0) of \(s.guests?.total ?? 0) guests running.")
        case (_, "failed"), (_, "aborted"):
            post("\(last.kind.capitalized) needs attention", (last.summary ?? "").isEmpty ? "Open RackPilot to see what happened." : last.summary!)
        default:
            break
        }
    }

    /// Runs a notification button. Called with the app in the background.
    static func handle(action: String, key: String) async {
        guard let p = Store.pairing else { return }
        do {
            let s = action == skipAction ? try await p.api.routine("skip", key: key) : try await p.api.routine("delay", key: key, minutes: 60)
            Store.lastStatus = s
            schedule(s)
            let zone = s.zone
            if action == skipAction {
                var text = "The rack stays on tonight."
                if case let .scheduled(_, at, _, _, _, _) = s.hero { text += " Next shutdown \(at.day(zone).lowercased()) at \(at.clock(zone))." }
                post("Skipped tonight", text, id: warnID)
            } else if case let .scheduled(_, at, _, _, _, _) = s.hero {
                post("Delayed", "The rack now shuts down at \(at.clock(zone)).", id: warnID)
            }
        } catch {
            post(action == skipAction ? "Couldn't skip" : "Couldn't delay", error.localizedDescription, id: warnID)
        }
    }

    static func scheduleRefresh() {
        let r = BGAppRefreshTaskRequest(identifier: refreshTask)
        r.earliestBeginDate = Date(timeIntervalSinceNow: 15 * 60)
        try? BGTaskScheduler.shared.submit(r)
    }
}
