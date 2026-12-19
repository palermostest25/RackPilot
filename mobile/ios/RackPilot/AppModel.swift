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
            UserDefaults.standard.removeObject(forKey: "alerted")
            if let status { Alerts.schedule(status) }
        }
    }
    private var poller: Task<Void, Never>?

    var url: String { Store.pairing?.url ?? "" }
    var pinned: Bool { Store.pairing?.pin != nil }

    /// Refresh every 15 seconds while the app is on screen.
    func foreground(_ on: Bool) {
        poller?.cancel()
        guard on, paired else { return }
        poller = Task { [weak self] in
            while !Task.isCancelled {
                await self?.refresh(quiet: true)
                try? await Task.sleep(for: .seconds(15))
            }
        }
    }

    func refresh(quiet: Bool = false) async {
        guard Store.pairing != nil else { return }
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
        guard let p = Store.pairing else { return }
        busy = label
        Task {
            do {
                let s = try await p.api.routine(action, key: key, at: at, minutes: minutes)
                Store.lastStatus = s
                UserDefaults.standard.removeObject(forKey: "alerted")
                Alerts.schedule(s)
                withAnimation(.snappy) { status = s }
                updated = Date()
                error = nil
                toast = done
                UINotificationFeedbackGenerator().notificationOccurred(.success)
            } catch {
                toast = error.localizedDescription
                UINotificationFeedbackGenerator().notificationOccurred(.error)
            }
            busy = nil
        }
    }

    func pair(_ link: PairLink, trusted: Bool = false) {
        busy = "pair"
        error = nil
        Task {
            var pin = link.pin
            // Typed by hand: show the certificate so the owner can compare it.
            if pin == nil, link.url.hasPrefix("https://"), !trusted {
                if !(await API.systemTrusted(link.url)), let presented = await API.presentedPin(link.url) {
                    trust = TrustPrompt(link: link, fingerprint: presented)
                    busy = nil
                    return
                }
            }
            if trusted { pin = trust?.fingerprint }
            trust = nil
            do {
                let token = try await API(base: link.url, token: nil, pin: pin).pair(code: link.code, name: UIDevice.current.name)
                Store.pairing = Pairing(url: link.url, token: token, pin: pin)
                Store.lastResult = ""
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
            await p?.api.unpair()
            Store.pairing = nil
            UNUserNotificationCenter.current().removeAllPendingNotificationRequests()
            poller?.cancel()
            withAnimation(.smooth) {
                paired = false
                status = nil
            }
        }
    }
}
