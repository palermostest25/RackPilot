import SwiftUI
import UserNotifications

struct SettingsView: View {
    @EnvironmentObject private var model: AppModel
    @Environment(\.dismiss) private var dismiss
    @State private var confirm = false
    @State private var allowed = true

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    Picker("Alert before shutdown", selection: $model.lead) {
                        Text("Off").tag(0)
                        Text("5 min").tag(5)
                        Text("10 min").tag(10)
                        Text("15 min").tag(15)
                        Text("30 min").tag(30)
                    }
                    if !allowed {
                        Button("Allow notifications in Settings") {
                            if let url = URL(string: UIApplication.openNotificationSettingsURLString) { UIApplication.shared.open(url) }
                        }
                    }
                } header: {
                    Text("Alerts")
                } footer: {
                    Text("The alert has Delay and Skip buttons. ntfy alerts from RackPilot keep working too.")
                }
                Section("Controller") {
                    LabeledContent("Address", value: model.url)
                    LabeledContent("Connection", value: !model.url.hasPrefix("https") ? "Not encrypted" : model.pinned ? "Encrypted · pinned certificate" : "Encrypted")
                    if let v = model.status?.version { LabeledContent("Version", value: v) }
                    if let z = model.status?.timezone { LabeledContent("Time zone", value: z) }
                }
                Section {
                    Button("Unpair this phone", role: .destructive) { confirm = true }
                }
            }
            .navigationTitle("Settings")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar { ToolbarItem(placement: .confirmationAction) { Button("Done") { dismiss() } } }
            .confirmationDialog("Unpair this phone?", isPresented: $confirm, titleVisibility: .visible) {
                Button("Unpair", role: .destructive) {
                    dismiss()
                    model.unpair()
                }
            } message: {
                Text("It stops alerts and can no longer change the routine. You can pair again any time.")
            }
            .task {
                let s = await UNUserNotificationCenter.current().notificationSettings()
                allowed = s.authorizationStatus == .authorized || s.authorizationStatus == .provisional
            }
        }
    }
}
