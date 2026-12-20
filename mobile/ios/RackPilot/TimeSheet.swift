import SwiftUI

/// The picked wall-clock time as the next instant after now, in the controller's zone.
func nextAt(hour: Int, minute: Int, zone: TimeZone, now: Date = Date()) -> Date {
    var cal = Calendar(identifier: .gregorian)
    cal.timeZone = zone
    var at = cal.date(bySettingHour: hour, minute: minute, second: 0, of: now) ?? now
    if at < now.addingTimeInterval(-60) { at = cal.date(byAdding: .day, value: 1, to: at) ?? at }
    return at
}

struct TimeSheet: View {
    var zone: TimeZone
    var at: Date
    var planned: Date
    var wake: Date?
    var set: (Date) -> Void
    @State private var picked = Date()
    @State private var relative: Date?
    @Environment(\.dismiss) private var dismiss

    private var target: Date {
        if picked == relative || picked == at { return picked }
        var cal = Calendar(identifier: .gregorian)
        cal.timeZone = zone
        let c = cal.dateComponents([.hour, .minute], from: picked)
        return nextAt(hour: c.hour ?? 0, minute: c.minute ?? 0, zone: zone)
    }

    var body: some View {
        NavigationStack {
            VStack(spacing: 18) {
                ScrollView(.horizontal, showsIndicators: false) {
                    HStack(spacing: 8) {
                        ForEach([-120, -60, -30, 30, 60, 120], id: \.self) { m in
                            Button((m < 0 ? "−" : "+") + human(Double(abs(m) * 60))) {
                                withAnimation(.snappy) {
                                    picked = at.addingTimeInterval(Double(m) * 60)
                                    relative = picked
                                }
                            }
                            .buttonStyle(.bordered)
                            .buttonBorderShape(.capsule)
                        }
                    }
                    .padding(.horizontal)
                }
                DatePicker("Time", selection: Binding(get: { picked }, set: { relative = nil; picked = $0 }), displayedComponents: .hourAndMinute)
                    .datePickerStyle(.wheel)
                    .labelsHidden()
                    .environment(\.timeZone, zone)
                    .environment(\.locale, Locale(identifier: "en_GB"))
                let t = target
                let diff = t.timeIntervalSince(planned)
                Text(t.day(zone)).font(.headline)
                Text(t <= Date() ? "That time has passed"
                     : abs(diff) < 60 ? "The usual time"
                     : diff < 0 ? "\(human(-diff)) earlier than usual · in \(human(t.timeIntervalSinceNow))"
                     : "\(human(diff)) later than usual")
                    .foregroundStyle(.secondary)
                if let wake { Text(t >= wake ? "Choose a time before wake-up" : "Still wakes at \(wake.clock(zone))").font(.footnote).foregroundStyle(.secondary) }
                Spacer()
                Button {
                    set(t)
                } label: {
                    Text("Shut down at \(t.clock(zone))").font(.headline).frame(maxWidth: .infinity, minHeight: 54)
                }
                .buttonStyle(.borderedProminent)
                .buttonBorderShape(.roundedRectangle(radius: 18))
                .disabled(t <= Date() || abs(t.timeIntervalSince(at)) < 60 || t >= (wake ?? .distantFuture))
                .padding(.horizontal)
            }
            .padding(.vertical)
            .navigationTitle("Shut down at")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar { ToolbarItem(placement: .cancellationAction) { Button("Cancel") { dismiss() } } }
            .onAppear { picked = at }
            .sensoryFeedback(.selection, trigger: picked)
        }
    }
}

/// Picks a new wake-up time for tonight / this morning (earlier or later than usual).
struct WakeSheet: View {
    var zone: TimeZone
    var at: Date
    var planned: Date
    var after: Date?
    var set: (Date) -> Void
    var reset: (() -> Void)?
    @State private var picked = Date()
    @State private var relative: Date?
    @Environment(\.dismiss) private var dismiss

    private var target: Date {
        if picked == relative || picked == at { return picked }
        var cal = Calendar(identifier: .gregorian)
        cal.timeZone = zone
        let c = cal.dateComponents([.hour, .minute], from: picked)
        let base = cal.startOfDay(for: planned)
        let cand = cal.date(bySettingHour: c.hour ?? 0, minute: c.minute ?? 0, second: 0, of: base) ?? planned
        // Choose the day closest to the planned wake within the 12-hour window.
        let prev = cal.date(byAdding: .day, value: -1, to: cand) ?? cand
        let next = cal.date(byAdding: .day, value: 1, to: cand) ?? cand
        return [prev, cand, next].min { abs($0.timeIntervalSince(planned)) < abs($1.timeIntervalSince(planned)) } ?? cand
    }

    var body: some View {
        NavigationStack {
            VStack(spacing: 18) {
                ScrollView(.horizontal, showsIndicators: false) {
                    HStack(spacing: 8) {
                        ForEach([-120, -60, -30, 30, 60, 120], id: \.self) { m in
                            Button((m < 0 ? "−" : "+") + human(Double(abs(m) * 60))) {
                                withAnimation(.snappy) {
                                    picked = at.addingTimeInterval(Double(m) * 60)
                                    relative = picked
                                }
                            }
                            .buttonStyle(.bordered)
                            .buttonBorderShape(.capsule)
                        }
                    }
                    .padding(.horizontal)
                }
                DatePicker("Wake time", selection: Binding(get: { picked }, set: { relative = nil; picked = $0 }), displayedComponents: .hourAndMinute)
                    .datePickerStyle(.wheel)
                    .labelsHidden()
                    .environment(\.timeZone, zone)
                    .environment(\.locale, Locale(identifier: "en_GB"))
                let t = target
                let now = Date()
                let diff = t.timeIntervalSince(planned)
                let tooSoon = after.map { t <= $0 } ?? false
                let tooFar = abs(diff) > 12 * 3600
                Text(t.day(zone)).font(.headline)
                Text(t <= now ? "That time has passed"
                     : tooSoon ? "Choose a time after shutdown"
                     : tooFar ? "Within 12 hours of the usual wake time"
                     : abs(diff) < 60 ? "The usual wake time"
                     : diff < 0 ? "\(human(-diff)) earlier than usual · in \(human(t.timeIntervalSince(now)))"
                     : "\(human(diff)) later than usual")
                    .foregroundStyle(.secondary)
                Spacer()
                VStack(spacing: 10) {
                    Button {
                        set(t)
                    } label: {
                        Text("Wake at \(t.clock(zone))").font(.headline).frame(maxWidth: .infinity, minHeight: 54)
                    }
                    .buttonStyle(.borderedProminent)
                    .buttonBorderShape(.roundedRectangle(radius: 18))
                    .disabled(t <= now || tooSoon || tooFar || abs(t.timeIntervalSince(at)) < 60)
                    if let reset, abs(at.timeIntervalSince(planned)) >= 60 {
                        Button("Back to usual \(planned.clock(zone))") { reset() }
                            .buttonStyle(.bordered)
                            .buttonBorderShape(.roundedRectangle(radius: 18))
                            .frame(maxWidth: .infinity)
                    }
                }
                .padding(.horizontal)
            }
            .padding(.vertical)
            .navigationTitle("Wake up at")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar { ToolbarItem(placement: .cancellationAction) { Button("Cancel") { dismiss() } } }
            .onAppear { picked = at }
            .sensoryFeedback(.selection, trigger: picked)
        }
    }
}
