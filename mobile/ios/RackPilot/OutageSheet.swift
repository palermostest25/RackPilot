import SwiftUI

/// Edits the power outage auto-shutdown and auto-recovery timings.
struct OutageSheet: View {
    @EnvironmentObject private var model: AppModel
    @Environment(\.dismiss) private var dismiss
    var initial: OutageConfig
    var masterArmed: Bool

    @State private var cfg = OutageConfig()

    private var dirty: Bool { cfg != initial }

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    HStack {
                        Text(cfg.name.isEmpty ? "Power group" : cfg.name).font(.headline)
                        Spacer()
                        let live = cfg.armed && masterArmed
                        Text(live ? "Armed" : cfg.armed ? "Master switch off" : "Monitor only")
                            .font(.caption.weight(.semibold))
                            .padding(.horizontal, 10).padding(.vertical, 4)
                            .background((live ? Color.good : Color.warn).opacity(0.18), in: Capsule())
                            .foregroundStyle(live ? Color.good : Color.warn)
                    }
                } footer: {
                    Text("Arming or disarming outage protection requires confirmation in RackPilot on the web.")
                }

                Section("Auto shut down on battery") {
                    Stepper("Wait before shutdown: \(cfg.graceMin) min", value: $cfg.graceMin, in: 0...120)
                    Stepper("Below battery: \(cfg.minChargePct)%", value: $cfg.minChargePct, in: 0...100, step: 5)
                    Stepper("Below runtime: \(cfg.minRuntimeMin) min", value: $cfg.minRuntimeMin, in: 0...1440)
                    Stepper(
                        cfg.maxOutageMin == 0 ? "Max time on battery: Off" : "Max time on battery: \(cfg.maxOutageMin) min",
                        value: $cfg.maxOutageMin,
                        in: 0...1440
                    )
                    Toggle("Cancel if power returns", isOn: $cfg.cancelIfMainsReturns)
                }

                Section("Auto turn back on") {
                    Picker("When power returns", selection: $cfg.recoveryMode) {
                        Text("Turn back on what was running").tag("previous")
                        Text("Stay off (manual start)").tag("remain_off")
                        if initial.recoveryMode == "list" {
                            Text("Start selected systems").tag("list")
                        }
                    }
                    if cfg.recoveryMode != "remain_off" {
                        Stepper("Steady mains wait: \(cfg.recoveryStableMin) min", value: $cfg.recoveryStableMin, in: 0...120)
                        Stepper("Battery recharge: \(cfg.minRechargePct)%", value: $cfg.minRechargePct, in: 0...100, step: 5)
                    }
                }
            }
            .navigationTitle("Power outage")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) { Button("Cancel") { dismiss() } }
                ToolbarItem(placement: .confirmationAction) {
                    Button(model.busy == "outage" ? "Saving…" : "Save") {
                        model.saveOutage(cfg) { dismiss() }
                    }
                    .disabled(!dirty || model.busy != nil)
                }
            }
            .onAppear { cfg = initial }
        }
    }
}
