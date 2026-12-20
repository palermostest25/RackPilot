import SwiftUI
import UserNotifications

struct SettingsView: View {
    @EnvironmentObject private var model: AppModel
    @Environment(\.dismiss) private var dismiss
    @State private var confirm = false
    @State private var showSchedule = false
    @State private var showOutage = false
    @State private var allowed = true

    var body: some View {
        NavigationStack {
            Form {
                if let s = model.status, (s.routine?.id.isEmpty == false || s.outage?.id.isEmpty == false) {
                    Section("Routine") {
                        if let r = s.routine, !r.id.isEmpty {
                            Button {
                                showSchedule = true
                            } label: {
                                HStack {
                                    VStack(alignment: .leading, spacing: 2) {
                                        Text("Permanent schedule").foregroundStyle(.primary)
                                        Text((r.startEnabled ? "\(r.shutdownAt) – \(r.startAt)" : "Shuts down \(r.shutdownAt)") + " · \(r.daysSummary)")
                                            .font(.caption).foregroundStyle(.secondary)
                                    }
                                    Spacer()
                                    Image(systemName: "chevron.right").font(.footnote).foregroundStyle(.tertiary)
                                }
                            }
                        }
                        if let o = s.outage, !o.id.isEmpty {
                            Button {
                                showOutage = true
                            } label: {
                                HStack {
                                    VStack(alignment: .leading, spacing: 2) {
                                        Text("Power outage").foregroundStyle(.primary)
                                        Text(o.summary).font(.caption).foregroundStyle(.secondary)
                                    }
                                    Spacer()
                                    Image(systemName: "chevron.right").font(.footnote).foregroundStyle(.tertiary)
                                }
                            }
                        }
                    }
                }
                Section {
                    Text("Routed to this app").font(.headline)
                    Text(model.status?.routes.description ?? "Waiting for controller")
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
                    Text("An admin can change routing in Phone app → Notifications on the controller. This phone only controls warning timing. Off mutes only warnings.")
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
            .sheet(isPresented: $showSchedule) {
                if let s = model.status, let r = s.routine, !r.id.isEmpty {
                    ScheduleSheet(routine: r, zone: s.zone).environmentObject(model)
                }
            }
            .sheet(isPresented: $showOutage) {
                if let s = model.status, let o = s.outage, !o.id.isEmpty {
                    OutageSheet(initial: o, masterArmed: s.armed ?? false).environmentObject(model)
                }
            }
            .task {
                let s = await UNUserNotificationCenter.current().notificationSettings()
                allowed = s.authorizationStatus == .authorized || s.authorizationStatus == .provisional
            }
        }
    }
}
