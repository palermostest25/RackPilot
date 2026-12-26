import SwiftUI
import UIKit

struct TrustPrompt: Identifiable {
    var link: PairLink
    var fingerprint: String
    var id: String { fingerprint }
}

@MainActor
final class AppModel: ObservableObject {
    @Published var paired = Store.pairing != nil
    @Published var status = Store.lastStatus
    @Published var updated: Date?
    @Published var loading = false
    @Published var busy: String?
    @Published var error: String?
    @Published var toast: String?
    @Published var trust: TrustPrompt?
    @Published var lead = Store.leadMinutes {
        didSet {
            Store.leadMinutes = lead
            if let current = Store.lastStatus { Alerts.schedule(current) }
        }
    }
    private var poller: Task<Void, Never>?

    init() {
        #if DEBUG
        // Screenshot mode for CI: a sample night without a controller.
        if let i = CommandLine.arguments.firstIndex(of: "-preview"), i + 1 < CommandLine.arguments.count {
            preview = true
            paired = true
            status = Self.sample(CommandLine.arguments[i + 1])
            updated = Date()
        }
        #endif
    }

    private(set) var preview = false

    #if DEBUG
    static func sample(_ kind: String) -> Status? {
        let f = ISO8601DateFormatter()
        f.timeZone = TimeZone(identifier: "Australia/Perth")
        func at(_ m: Double) -> String { f.string(from: Date().addingTimeInterval(m * 60)) }
        let tail = #""hosts":[{"id":"nas","name":"TrueNAS","state":"on"},{"id":"pve","name":"proxmox","state":"on"}],"guests":{"running":37,"total":45},"ups":{"name":"powershield","online":true,"charge":100,"runtime_s":2460,"load_w":231},"last":{"id":"j0","kind":"startup","state":"completed","finished_at":"\#(at(-900))","total":2,"done":2}"#
        let json: String
        switch kind {
        case "warning":
            json = #"{"timezone":"Australia/Perth","version":"v0.5.2","armed":true,"routine":{"name":"Night","armed":true,"shutdown_at":"23:00","start_at":"06:00","start_enabled":true,"warning_min":5,"days":[true,true,true,true,true,true,true],"next":{"key":"k","at":"\#(at(8))","planned":"\#(at(8))","wake_key":"w","wake_at":"\#(at(428))","wake_planned":"\#(at(428))"}},"job":{"id":"j","key":"k","kind":"shutdown","state":"pending"},\#(tail)}"#
        case "asleep":
            json = #"{"timezone":"Australia/Perth","version":"v0.5.2","armed":true,"routine":{"name":"Night","armed":true,"shutdown_at":"23:00","start_at":"06:00","start_enabled":true,"warning_min":5,"days":[true,true,true,true,true,true,true]},"asleep":{"since":"\#(at(-60))","wake_key":"w","wake_at":"\#(at(360))","wake_planned":"\#(at(360))"},"hosts":[{"id":"nas","name":"TrueNAS","state":"off"},{"id":"pve","name":"proxmox","state":"off"}],"guests":{"running":0,"total":45},"ups":{"name":"powershield","online":true,"charge":100,"runtime_s":9000,"load_w":38},"last":{"id":"j1","kind":"shutdown","state":"completed","finished_at":"\#(at(-60))","total":47,"done":47}}"#
        default:
            json = #"{"timezone":"Australia/Perth","version":"v0.5.2","armed":true,"routine":{"name":"Night","armed":true,"shutdown_at":"23:00","start_at":"06:00","start_enabled":true,"warning_min":5,"days":[true,true,true,true,true,true,true],"next":{"key":"k","at":"\#(at(95))","planned":"\#(at(215))","wake_key":"w","wake_at":"\#(at(635))","wake_planned":"\#(at(635))"}},\#(tail)}"#
        }
        return try? Status.decode(Data(json.utf8))
    }
    #endif

    var url: String { Store.pairing?.url ?? "" }
    var pinned: Bool { Store.pairing?.pin != nil }

    /// Refresh every 15 seconds while the app is on screen.
    func foreground(_ on: Bool) {
        poller?.cancel()
        guard on, paired, !preview else { return }
        poller = Task { [weak self] in
            while !Task.isCancelled {
                await self?.refresh(quiet: true)
                try? await Task.sleep(for: .seconds(15))
            }
        }
    }

    func refresh(quiet: Bool = false) async {
        guard Store.pairing != nil else { paired = false; status = nil; return }
        if !quiet { loading = true }
        let s = await Alerts.sync()
        loading = false
        if Store.pairing == nil {
            paired = false
            status = nil
            error = "This phone was unpaired in RackPilot. Pair it again."
            return
        }
        if let s {
            status = s
            updated = Date()
            error = nil
        } else {
            error = "Can't reach RackPilot. Are you on your home network?"
        }
    }

    func act(_ label: String, _ action: String, key: String, at: Date? = nil, minutes: Int? = nil, done: String) {
        guard busy == nil, let p = Store.pairing else { return }
        busy = label
        Task {
            do {
                let s = try await p.api.routine(action, key: key, at: at, minutes: minutes)
                guard p == Store.pairing else { busy = nil; return }
                Store.lastStatus = s
                Alerts.schedule(s, actionKey: key)
                withAnimation(.snappy) { status = s }
                updated = Date()
                error = nil
                toast = done
                UINotificationFeedbackGenerator().notificationOccurred(.success)
            } catch let e as APIError where e.unauthorized {
                if Store.pairing == p {
                    Alerts.forget()
                    paired = false
                    status = nil
                    error = e.message
                }
            } catch {
                toast = error.localizedDescription
                UINotificationFeedbackGenerator().notificationOccurred(.error)
            }
            busy = nil
        }
    }

    func saveSchedule(shutdownAt: String, startAt: String, startEnabled: Bool, days: [Bool], warningMin: Int, onSuccess: @escaping () -> Void) {
        guard busy == nil, let p = Store.pairing else { return }
        busy = "schedule"
        Task {
            do {
                let s = try await p.api.schedule(shutdownAt: shutdownAt, startAt: startAt, startEnabled: startEnabled, days: days, warningMin: warningMin)
                guard p == Store.pairing else { busy = nil; return }
                Store.lastStatus = s
                Alerts.schedule(s)
                withAnimation(.snappy) { status = s }
                updated = Date()
                error = nil
                toast = "Schedule saved"
                UINotificationFeedbackGenerator().notificationOccurred(.success)
                onSuccess()
            } catch let e as APIError where e.unauthorized {
                if Store.pairing == p {
                    Alerts.forget()
                    paired = false
                    status = nil
                    error = e.message
                }
            } catch {
                toast = error.localizedDescription
                UINotificationFeedbackGenerator().notificationOccurred(.error)
            }
            busy = nil
        }
    }

    func saveOutage(_ cfg: OutageConfig, onSuccess: @escaping () -> Void) {
        guard busy == nil, let p = Store.pairing else { return }
        busy = "outage"
        Task {
            do {
                let s = try await p.api.outage(cfg)
                guard p == Store.pairing else { busy = nil; return }
                Store.lastStatus = s
                withAnimation(.snappy) { status = s }
                updated = Date()
                error = nil
                toast = "Power outage settings saved"
                UINotificationFeedbackGenerator().notificationOccurred(.success)
                onSuccess()
            } catch let e as APIError where e.unauthorized {
                if Store.pairing == p {
                    Alerts.forget()
                    paired = false
                    status = nil
                    error = e.message
                }
            } catch {
                toast = error.localizedDescription
                UINotificationFeedbackGenerator().notificationOccurred(.error)
            }
            busy = nil
        }
    }

    func climateCommand(id: String, name: String, command: String, runSec: Int? = nil) {
        guard busy == nil, let p = Store.pairing else { return }
        busy = "climate:\(id):\(command)"
        let done: String
        if let runSec, runSec > 0 {
            done = "\(name) running for \(runSec / 3600) h"
        } else {
            done = command == "on" ? "\(name) turned on" : command == "off" ? "\(name) turned off" : "\(name) set to auto"
        }
        Task {
            do {
                let s = try await p.api.climate(id: id, command: command, runSec: runSec)
                guard p == Store.pairing else { busy = nil; return }
                Store.lastStatus = s
                withAnimation(.snappy) { status = s }
                updated = Date()
                error = nil
                toast = done
                UINotificationFeedbackGenerator().notificationOccurred(.success)
            } catch let e as APIError where e.unauthorized {
                if Store.pairing == p {
                    Alerts.forget()
                    paired = false
                    status = nil
                    error = e.message
                }
            } catch {
                toast = error.localizedDescription
                UINotificationFeedbackGenerator().notificationOccurred(.error)
            }
            busy = nil
        }
    }

    func saveClimateRule(id: String, name: String, onAboveC: Double, offAtOrBelowC: Double, minOnSec: Int, autoArmed: Bool, onSuccess: @escaping () -> Void) {
        guard busy == nil, let p = Store.pairing else { return }
        busy = "climate-rule:\(id)"
        Task {
            do {
                let s = try await p.api.climateRule(id: id, onAboveC: onAboveC, offAtOrBelowC: offAtOrBelowC, minOnSec: minOnSec, autoArmed: autoArmed)
                guard p == Store.pairing else { busy = nil; return }
                Store.lastStatus = s
                withAnimation(.snappy) { status = s }
                updated = Date()
                error = nil
                toast = "\(name) rule saved"
                UINotificationFeedbackGenerator().notificationOccurred(.success)
                onSuccess()
            } catch let e as APIError where e.unauthorized {
                if Store.pairing == p {
                    Alerts.forget()
                    paired = false
                    status = nil
                    error = e.message
                }
            } catch {
                toast = error.localizedDescription
                UINotificationFeedbackGenerator().notificationOccurred(.error)
            }
            busy = nil
        }
    }

    func pair(_ link: PairLink, approvedPin: String? = nil) {
        guard !paired, busy == nil else { return }
        busy = "pair"
        error = nil
        Task {
            let pin = approvedPin ?? link.pin
            // Typed by hand: show the certificate so the owner can compare it.
            if pin == nil, link.url.hasPrefix("https://") {
                if !(await API.systemTrusted(link.url)), let presented = await API.presentedPin(link.url) {
                    trust = TrustPrompt(link: link, fingerprint: presented)
                    busy = nil
                    return
                }
            }
            trust = nil
            do {
                let token = try await API(base: link.url, token: nil, pin: pin).pair(code: link.code, name: UIDevice.current.name)
                Store.pairing = Pairing(url: link.url, token: token, pin: pin)
                guard Store.pairing?.token == token else {
                    await API(base: link.url, token: token, pin: pin).unpair()
                    throw APIError(message: "Could not save this pairing in Keychain.")
                }
                withAnimation(.smooth) { paired = true }
                toast = "Paired with RackPilot"
                _ = await Alerts.requestPermission()
                await refresh()
                foreground(true)
            } catch {
                self.error = error.localizedDescription
            }
            busy = nil
        }
    }

    func unpair() {
        let p = Store.pairing
        Task {
            Alerts.forget()
            poller?.cancel()
            withAnimation(.smooth) {
                paired = false
                status = nil
                updated = nil
                toast = nil
            }
            await p?.api.unpair()
        }
    }
}
