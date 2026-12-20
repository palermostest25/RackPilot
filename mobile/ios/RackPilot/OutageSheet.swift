import SwiftUI

/// Edits the power outage auto-shutdown and auto-recovery timings in plain language.
struct OutageSheet: View {
    @EnvironmentObject private var model: AppModel
    @Environment(\.dismiss) private var dismiss
    var initial: OutageConfig
    var masterArmed: Bool

    @State private var cfg = OutageConfig()

    private var dirty: Bool { cfg != initial }

    private var shutdownSummary: String {
        var parts = [String]()
        if cfg.graceMin > 0 { parts.append("after \(cfg.graceMin) min on battery") }
        else { parts.append("as soon as power drops") }
        var early = [String]()
        if cfg.minChargePct > 0 { early.append("\(cfg.minChargePct)% battery") }
        if cfg.minRuntimeMin > 0 { early.append("\(cfg.minRuntimeMin) min left") }
        if !early.isEmpty {
            parts.append("or sooner if the UPS hits " + early.joined(separator: " or "))
        }
        return "Shuts down " + parts.joined(separator: ", ") + "."
    }

    private var recoverySummary: String {
        if cfg.recoveryMode == "remain_off" {
            return "Stays off until you turn it back on manually."
        }
        var waits = [String]()
        if cfg.recoveryStableMin > 0 { waits.append("\(cfg.recoveryStableMin) min of steady power") }
        if cfg.minRechargePct > 0 { waits.append("\(cfg.minRechargePct)% battery") }
        if waits.isEmpty { return "Turns the rack back on as soon as power returns." }
        return "Waits for " + waits.joined(separator: " and ") + ", then turns the rack back on."
    }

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
                    VStack(alignment: .leading, spacing: 6) {
                        Text(shutdownSummary).font(.subheadline)
                        Text(recoverySummary).font(.subheadline).foregroundStyle(.secondary)
                    }
                    .padding(.vertical, 2)
                } footer: {
                    Text("Arming or disarming outage protection requires confirmation in RackPilot on the web.")
                }

                Section {
                    LabeledStepper(
                        title: "Wait before shutting down",
                        valueText: cfg.graceMin == 0 ? "Immediately" : "\(cfg.graceMin) min",
                        help: "Ignores brief power blips. Shuts down if power stays out this long.",
                        value: $cfg.graceMin,
                        range: 0...120,
                        step: 1
                    )
                    LabeledStepper(
                        title: "Or if battery drops to",
                        valueText: "\(cfg.minChargePct)%",
                        help: "Don't wait for the timer if the UPS charge reaches this level.",
                        value: $cfg.minChargePct,
                        range: 0...100,
                        step: 5
                    )
                    LabeledStepper(
                        title: "Or if runtime drops to",
                        valueText: "\(cfg.minRuntimeMin) min",
                        help: "Shut down early if the UPS estimates less than this much time left.",
                        value: $cfg.minRuntimeMin,
                        range: 0...1440,
                        step: 1
                    )
                    Toggle(isOn: $cfg.cancelIfMainsReturns) {
                        VStack(alignment: .leading, spacing: 2) {
                            Text("Cancel if power comes back")
                            Text("Stops the countdown if mains returns before shutdown starts.")
                                .font(.caption).foregroundStyle(.secondary)
                        }
                    }
                } header: {
                    Text("When power goes out")
                } footer: {
                    Text("Whichever limit is reached first starts a clean shutdown.")
                }

                Section("When power comes back") {
                    if initial.recoveryMode == "list" {
                        Picker("Action", selection: $cfg.recoveryMode) {
                            Text("Turn back on what was running").tag("previous")
                            Text("Start selected systems").tag("list")
                            Text("Stay off (manual start)").tag("remain_off")
                        }
                    } else {
                        Toggle(isOn: Binding(
                            get: { cfg.recoveryMode != "remain_off" },
                            set: { cfg.recoveryMode = $0 ? "previous" : "remain_off" }
                        )) {
                            VStack(alignment: .leading, spacing: 2) {
                                Text("Turn back on automatically")
                                Text("Restarts everything that was running before the outage.")
                                    .font(.caption).foregroundStyle(.secondary)
                            }
                        }
                    }
                    if cfg.recoveryMode != "remain_off" {
                        LabeledStepper(
                            title: "Wait for steady power",
                            valueText: "\(cfg.recoveryStableMin) min",
                            help: "Makes sure mains power stays stable before starting the servers.",
                            value: $cfg.recoveryStableMin,
                            range: 0...120,
                            step: 1
                        )
                        LabeledStepper(
                            title: "Wait for battery charge",
                            valueText: "\(cfg.minRechargePct)%",
                            help: "Ensures enough battery is left in case power drops again.",
                            value: $cfg.minRechargePct,
                            range: 0...100,
                            step: 5
                        )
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

private struct LabeledStepper: View {
    var title: String
    var valueText: String
    var help: String
    @Binding var value: Int
    var range: ClosedRange<Int>
    var step: Int

    var body: some View {
        Stepper(value: $value, in: range, step: step) {
            VStack(alignment: .leading, spacing: 2) {
                HStack(spacing: 6) {
                    Text(title)
                    Text(valueText).fontWeight(.semibold).foregroundStyle(.tint).monospacedDigit()
                }
                Text(help).font(.caption).foregroundStyle(.secondary)
            }
        }
    }
}
