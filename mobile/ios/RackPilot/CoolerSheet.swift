import SwiftUI

/// Lets the owner start a timed cooler run for 1, 2, 4, 8, 12, or 24 hours.
struct CoolerTimerSheet: View {
    @Environment(\.dismiss) private var dismiss
    var device: ClimateDevice
    var zone: TimeZone
    var busy: Bool
    var onPick: (Int) -> Void

    private let hours = [1, 2, 4, 8, 12, 24]

    var body: some View {
        NavigationStack {
            List {
                Section {
                    ForEach(hours, id: \.self) { h in
                        let end = Date().addingTimeInterval(TimeInterval(h * 3600))
                        Button {
                            onPick(h * 3600)
                            dismiss()
                        } label: {
                            HStack {
                                Text(h == 1 ? "1 hour" : "\(h) hours")
                                    .font(.headline)
                                    .foregroundStyle(.primary)
                                Spacer()
                                Text("Turns off at \(end.clock(zone))")
                                    .font(.subheadline)
                                    .monospacedDigit()
                                    .foregroundStyle(.secondary)
                            }
                            .padding(.vertical, 4)
                        }
                        .disabled(busy)
                    }
                } header: {
                    Text("Turn \(device.name) on for…")
                } footer: {
                    let hi = Int((device.onAboveC ?? 32).rounded())
                    Text("Your chosen time replaces the normal minimum run. When it ends, \(device.name) turns off unless rack air is still above \(hi) °C with automatic on.")
                }
            }
            .navigationTitle("Timed run")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("Cancel") { dismiss() }
                }
            }
        }
    }
}

/// Edits automatic cooling on/off, turn-on/off temperatures, and minimum run time.
struct CoolerRuleSheet: View {
    @EnvironmentObject private var model: AppModel
    @Environment(\.dismiss) private var dismiss
    var device: ClimateDevice

    @State private var autoArmed = false
    @State private var onAboveC = 32.0
    @State private var offAtOrBelowC = 30.0
    @State private var minOnHours = 4
    @State private var confirmAuto = false

    private var initialAuto: Bool { device.autoArmed ?? false }
    private var dirty: Bool {
        autoArmed != initialAuto
            || abs(onAboveC - (device.onAboveC ?? 32)) > 0.05
            || abs(offAtOrBelowC - (device.offAtOrBelowC ?? 30)) > 0.05
            || minOnHours != max(0, Int(((device.minOnSec ?? 14400) + 1800) / 3600))
    }

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    Toggle("Automatic cooling", isOn: $autoArmed)
                    Text(autoArmed
                         ? "Turns on above \(fmtTemp(onAboveC)) °C, stays on at least \(minOnHours) h, then turns off at or below \(fmtTemp(offAtOrBelowC)) °C."
                         : "Automatic temperature control is off. Manual On, Off, and Timed run still work.")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                } header: {
                    Text(device.name)
                } footer: {
                    if autoArmed && device.automationArmed == false {
                        Text("The controller's automation master switch is currently off, so automatic switching will wait until it is armed.")
                    }
                }

                Section("Temperature rule") {
                    Stepper(value: $onAboveC, in: 15...50, step: 0.5) {
                        HStack {
                            Text("Turn on above")
                            Spacer()
                            Text("\(fmtTemp(onAboveC)) °C").monospacedDigit().foregroundStyle(.secondary)
                        }
                    }
                    .onChange(of: onAboveC) { _, next in
                        if offAtOrBelowC > next - 0.5 { offAtOrBelowC = next - 0.5 }
                    }

                    Stepper(value: $offAtOrBelowC, in: 10...max(10, onAboveC - 0.5), step: 0.5) {
                        HStack {
                            Text("Turn off at or below")
                            Spacer()
                            Text("\(fmtTemp(offAtOrBelowC)) °C").monospacedDigit().foregroundStyle(.secondary)
                        }
                    }

                    Stepper(value: $minOnHours, in: 0...24, step: 1) {
                        HStack {
                            Text("Minimum run time")
                            Spacer()
                            Text(minOnHours == 0 ? "None" : "\(minOnHours) h").monospacedDigit().foregroundStyle(.secondary)
                        }
                    }
                }
            }
            .navigationTitle("Cooler rule")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("Cancel") { dismiss() }
                }
                ToolbarItem(placement: .confirmationAction) {
                    Button("Save") {
                        if autoArmed && !initialAuto {
                            confirmAuto = true
                        } else {
                            commit()
                        }
                    }
                    .disabled(!dirty || model.busy != nil)
                }
            }
            .confirmationDialog("Enable automatic cooling?", isPresented: $confirmAuto, titleVisibility: .visible) {
                Button("Enable automatic") { commit() }
            } message: {
                Text("\(device.name) will turn on automatically when rack air rises above \(fmtTemp(onAboveC)) °C.")
            }
            .onAppear {
                autoArmed = device.autoArmed ?? false
                onAboveC = device.onAboveC ?? 32
                offAtOrBelowC = device.offAtOrBelowC ?? 30
                minOnHours = max(0, Int(((device.minOnSec ?? 14400) + 1800) / 3600))
            }
        }
    }

    private func commit() {
        model.saveClimateRule(
            id: device.id,
            name: device.name,
            onAboveC: onAboveC,
            offAtOrBelowC: offAtOrBelowC,
            minOnSec: minOnHours * 3600,
            autoArmed: autoArmed
        ) {
            dismiss()
        }
    }

    private func fmtTemp(_ v: Double) -> String {
        v.truncatingRemainder(dividingBy: 1) == 0 ? "\(Int(v))" : String(format: "%.1f", v)
    }
}
