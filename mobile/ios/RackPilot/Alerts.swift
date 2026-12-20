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

    static func alreadyAlerted(tag: String, delivered: String?, scheduled: String?, fire: Date?, now: Date) -> Bool {
        delivered == tag || (scheduled == tag && fire.map { $0 <= now } == true)
    }

    // A local notification can fire and be dismissed while the app is suspended.
    // Remember the scheduled instant as well as the last immediate delivery.
    @MainActor
    static func schedule(_ status: Status, actionKey: String? = nil) {
        let center = UNUserNotificationCenter.current()
        let prefs = UserDefaults.standard
        let lead = Store.leadMinutes
        let now = Date()
        let previous = prefs.string(forKey: "scheduledTag")
        let oldFire = prefs.object(forKey: "scheduledFire") as? Date
        func cancel() {
            center.removePendingNotificationRequests(withIdentifiers: [warnID])
            prefs.removeObject(forKey: "scheduledTag")
            prefs.removeObject(forKey: "scheduledFire")
        }
        if let previous, let oldFire, oldFire <= now {
            prefs.set(previous, forKey: "alerted")
            cancel()
        }
        guard status.routes.warning != false, lead > 0,
              case let .scheduled(key, at, _, _, wake, _, _, dryRun) = status.hero, at > now else {
            cancel()
            center.removeDeliveredNotifications(withIdentifiers: [warnID])
            return
        }
        let tag = key + "@\(Int(at.timeIntervalSince1970))"
        let delivered = prefs.string(forKey: "alerted")
        if delivered != tag || actionKey != nil {
            center.removeDeliveredNotifications(withIdentifiers: [warnID])
        }
        if alreadyAlerted(tag: tag, delivered: delivered, scheduled: previous, fire: oldFire, now: now) {
            cancel()
            return
        }
        let fire = at.addingTimeInterval(-Double(lead) * 60)
        let wait = fire.timeIntervalSince(now)
        if wait <= 0 {
            cancel()
            prefs.set(tag, forKey: "alerted")
            guard key != actionKey else { return }
        } else {
            prefs.set(tag, forKey: "scheduledTag")
            prefs.set(fire, forKey: "scheduledFire")
        }
        let zone = status.zone
        let c = UNMutableNotificationContent()
        c.title = "Rack shuts down at \(at.clock(zone))"
        var body = wait > 0 ? "In \(lead) minutes." : "In \(human(at.timeIntervalSince(now)))."
        if let wake { body += " Wakes at \(wake.clock(zone))." }
        if dryRun { body += " Dry run: nothing powers off." }
        c.body = body
        c.sound = .default
        c.categoryIdentifier = category
        c.interruptionLevel = .timeSensitive
        c.userInfo = ["key": key, "tag": tag]
        let trigger = wait > 0 ? UNTimeIntervalNotificationTrigger(timeInterval: wait, repeats: false) : nil
        center.add(UNNotificationRequest(identifier: warnID, content: c, trigger: trigger)) { error in
            guard error != nil else { return }
            Task { @MainActor in
                if prefs.string(forKey: "scheduledTag") == tag && prefs.object(forKey: "scheduledFire") as? Date == fire {
                    prefs.removeObject(forKey: "scheduledTag")
                    prefs.removeObject(forKey: "scheduledFire")
                }
            }
        }
    }

    @MainActor
    static func forget() {
        Store.pairing = nil
        UNUserNotificationCenter.current().removeAllPendingNotificationRequests()
        UNUserNotificationCenter.current().removeAllDeliveredNotifications()
    }

    static func post(_ title: String, _ body: String, id: String = "result") {
        let c = UNMutableNotificationContent()
        c.title = title
        c.body = body
        c.sound = .default
        UNUserNotificationCenter.current().add(UNNotificationRequest(identifier: id, content: c, trigger: nil))
    }

    /// Fetch, remember, reschedule and report finished nights.
    @MainActor
    @discardableResult
    static func sync() async -> Status? {
        guard let p = Store.pairing else { return nil }
        do {
            let before = Store.lastStatus
            let s = try await p.api.status()
            guard Store.pairing == p else { return nil }
            guard Store.lastStatus == before else { return Store.lastStatus }
            Store.lastStatus = s
            schedule(s)
            report(s)
            return s
        } catch let e as APIError where e.unauthorized {
            if Store.pairing == p { forget() }
            return nil
        } catch {
            return nil
        }
    }

    private static func report(_ s: Status) {
        let tag = s.last.map { $0.id + ":" + $0.state } ?? "none"
        let changed = !Store.lastResult.isEmpty && tag != Store.lastResult
        Store.lastResult = tag
        if let job = s.job, job.state == "blocked", UserDefaults.standard.string(forKey: "blocked") != job.id {
            UserDefaults.standard.set(job.id, forKey: "blocked")
            if s.routes.allows(job) {
                post("Rack needs attention", (job.summary ?? "").isEmpty ? "A step is blocked. Open RackPilot for details." : job.summary!)
                return
            }
        }
        guard changed, let last = s.last, s.routes.allows(last) else { return }
        let zone = s.zone
        switch (last.kind, last.state) {
        case ("shutdown", "completed"):
            post("Rack is asleep", "Everything shut down cleanly." + (parseTime(s.asleep?.wakeAt).map { " Wakes at \($0.clock(zone))." } ?? ""))
        case ("startup", "completed"):
            post("Rack is back up", "Hosts started. \(s.guests?.running ?? 0) of \(s.guests?.total ?? 0) guests running.")
        case (_, "failed"), (_, "aborted"), (_, "blocked"):
            post("\(last.kind.capitalized) needs attention", (last.summary ?? "").isEmpty ? "Open RackPilot to see what happened." : last.summary!)
        default:
            break
        }
    }

    /// Runs a notification button. Called with the app in the background.
    @MainActor
    static func handle(action: String, key: String, tag: String) async {
        guard let p = Store.pairing, let cached = Store.lastStatus,
              Store.leadMinutes > 0, cached.routes.warning != false,
              case let .scheduled(current, at, _, _, _, _, _, _) = cached.hero, current == key, at > Date(),
              tag == key + "@\(Int(at.timeIntervalSince1970))" else { return }
        do {
            let s = action == skipAction ? try await p.api.routine("skip", key: key) : try await p.api.routine("delay", key: key, minutes: 60)
            guard Store.pairing == p else { return }
            Store.lastStatus = s
            schedule(s, actionKey: key)
            let zone = s.zone
            if action == skipAction {
                var text = "The rack stays on tonight."
                if case let .scheduled(_, at, _, _, _, _, _, _) = s.hero { text += " Next shutdown \(at.day(zone).lowercased()) at \(at.clock(zone))." }
                post("Skipped tonight", text, id: "action-feedback")
            } else if case let .scheduled(_, at, _, _, _, _, _, _) = s.hero {
                post("Delayed", "The rack now shuts down at \(at.clock(zone)).", id: "action-feedback")
            }
        } catch let e as APIError where e.unauthorized {
            if Store.pairing == p { forget() }
        } catch {
            guard Store.pairing == p else { return }
            post(action == skipAction ? "Couldn't skip" : "Couldn't delay", error.localizedDescription, id: "action-feedback")
        }
    }

    static func scheduleRefresh() {
        let r = BGAppRefreshTaskRequest(identifier: refreshTask)
        r.earliestBeginDate = Date(timeIntervalSinceNow: 15 * 60)
        try? BGTaskScheduler.shared.submit(r)
    }
}
