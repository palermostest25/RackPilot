import SwiftUI

/// Edits the permanent routine schedule (times, auto wake-up, weekdays, warning).
struct ScheduleSheet: View {
    @EnvironmentObject private var model: AppModel
    @Environment(\.dismiss) private var dismiss
    var routine: Routine
    var zone: TimeZone

    @State private var shutdownDate = Date()
    @State private var startDate = Date()
    @State private var startEnabled = true
    @State private var days = Array(repeating: true, count: 7)
    @State private var warningMin = 5

    private static let dayOrder: [(Int, String)] = [
        (1, "Mon"), (2, "Tue"), (3, "Wed"), (4, "Thu"), (5, "Fri"), (6, "Sat"), (0, "Sun"),
    ]

    private func dateFromHHMM(_ hhmm: String, fallbackHour: Int) -> Date {
        let parts = hhmm.split(separator: ":").compactMap { Int($0) }
        let h = parts.count == 2 ? parts[0] : fallbackHour
        let m = parts.count == 2 ? parts[1] : 0
        var cal = Calendar(identifier: .gregorian)
        cal.timeZone = zone
        return cal.date(bySettingHour: h, minute: m, second: 0, of: Date()) ?? Date()
    }

    private func hhmm(_ d: Date) -> String { d.clock(zone) }

    private var shutdownHHMM: String { hhmm(shutdownDate) }
    private var startHHMM: String { hhmm(startDate) }

    private var validationError: String? {
        if !days.contains(true) { return "Select at least one day." }
        if startEnabled && shutdownHHMM == startHHMM { return "Shutdown and wake-up times must differ." }
        return nil
    }

    private var dirty: Bool {
        shutdownHHMM != routine.shutdownAt ||
        startHHMM != routine.startAt ||
        startEnabled != routine.startEnabled ||
        days != routine.activeDays ||
        warningMin != routine.warningMin
    }

    private var warningChoices: [Int] {
        var list = [0, 5, 10, 15, 30]
        if !list.contains(warningMin) {
            list.append(warningMin)
            list.sort()
        }
        return list
    }

    var body: some View {
        NavigationStack {
            Form {
                Section("Times (\(zone.identifier))") {
                    DatePicker("Shut down at", selection: $shutdownDate, displayedComponents: .hourAndMinute)
                        .environment(\.timeZone, zone)
                        .environment(\.locale, Locale(identifier: "en_GB"))
                    Toggle("Automatic wake-up", isOn: $startEnabled)
                    if startEnabled {
                        DatePicker("Wake up at", selection: $startDate, displayedComponents: .hourAndMinute)
                            .environment(\.timeZone, zone)
                            .environment(\.locale, Locale(identifier: "en_GB"))
                    }
                }
                Section("Days") {
                    HStack(spacing: 6) {
                        ForEach(Self.dayOrder, id: \.0) { idx, label in
                            let on = days[idx]
                            Button {
                                days[idx].toggle()
                            } label: {
                                Text(label)
                                    .font(.caption.weight(.semibold))
                                    .frame(maxWidth: .infinity, minHeight: 36)
                                    .background(on ? Color.accentColor : Color(uiColor: .tertiarySystemFill), in: RoundedRectangle(cornerRadius: 10, style: .continuous))
                                    .foregroundStyle(on ? Color.white : Color.primary)
                            }
                            .buttonStyle(.plain)
                            .accessibilityAddTraits(on ? .isSelected : [])
                        }
                    }
                    HStack(spacing: 12) {
                        Button("Every day") { days = Array(repeating: true, count: 7) }
                        Button("Weekdays") { days = [false, true, true, true, true, true, false] }
                        Button("Weekends") { days = [true, false, false, false, false, false, true] }
                    }
                    .font(.caption)
                    .buttonStyle(.borderless)
                }
                Section {
                    Picker("Warning before shutdown", selection: $warningMin) {
                        ForEach(warningChoices, id: \.self) { m in
                            Text(m == 0 ? "Off" : "\(m) min").tag(m)
                        }
                    }
                } footer: {
                    Text("Changes the permanent schedule for future nights. Targets and arming stay in RackPilot on the web.")
                }
                if let err = validationError {
                    Section {
                        Text(err).foregroundStyle(.red).font(.footnote)
                    }
                }
            }
            .navigationTitle("Permanent schedule")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) { Button("Cancel") { dismiss() } }
                ToolbarItem(placement: .confirmationAction) {
                    Button(model.busy == "schedule" ? "Saving…" : "Save") {
                        model.saveSchedule(
                            shutdownAt: shutdownHHMM,
                            startAt: startHHMM,
                            startEnabled: startEnabled,
                            days: days,
                            warningMin: warningMin
                        ) { dismiss() }
                    }
                    .disabled(!dirty || validationError != nil || model.busy != nil)
                }
            }
            .onAppear {
                shutdownDate = dateFromHHMM(routine.shutdownAt, fallbackHour: 23)
                startDate = dateFromHHMM(routine.startAt, fallbackHour: 6)
                startEnabled = routine.startEnabled
                days = routine.activeDays
                warningMin = routine.warningMin
            }
        }
    }
}
