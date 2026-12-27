import SwiftUI

struct HomeView: View {
    @EnvironmentObject private var model: AppModel
    @State private var showTime = false
    @State private var showWake = false
    @State private var showSchedule = false
    @State private var showOutage = false
    @State private var timerDevice: ClimateDevice?
    @State private var ruleDevice: ClimateDevice?
    @State private var showSettings = false
    @State private var confirmSkip = false

    var body: some View {
        NavigationStack {
            ScrollView {
                VStack(spacing: 14) {
                    liveBadge.frame(maxWidth: .infinity, alignment: .leading).padding(.top, -6)
                    if let status = model.status {
                        TimelineView(.periodic(from: .now, by: 1)) { t in
                            content(status, now: t.date)
                        }
                    } else {
                        RoundedRectangle(cornerRadius: 28).fill(.background.secondary).frame(height: 260)
                            .overlay(Text(model.error ?? "Loading…").foregroundStyle(.secondary).multilineTextAlignment(.center).padding())
                    }
                    if let e = model.error, model.status != nil {
                        Text(e).font(.footnote).foregroundStyle(.red).multilineTextAlignment(.center)
                    }
                }
                .padding(.horizontal, 18)
                .padding(.bottom, 24)
            }
            .background(Color(uiColor: .systemGroupedBackground))
            .refreshable { await model.refresh() }
            .navigationTitle(model.status?.routine?.name.isEmpty == false ? model.status!.routine!.name : "RackPilot")
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) {
                    Button { showSettings = true } label: { Image(systemName: "gearshape") }.accessibilityLabel("Settings")
                }
            }
            .sheet(isPresented: $showSettings) { SettingsView().environmentObject(model) }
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
            .sheet(item: $timerDevice) { device in
                if let s = model.status {
                    CoolerTimerSheet(device: device, zone: s.zone, busy: model.busy != nil) { runSec in
                        model.climateCommand(id: device.id, name: device.name, command: "on", runSec: runSec)
                    }
                    .presentationDetents([.medium, .large])
                }
            }
            .sheet(item: $ruleDevice) { device in
                CoolerRuleSheet(device: device).environmentObject(model)
            }
            .sheet(isPresented: $showTime) {
                if let s = model.status, case let .scheduled(key, at, planned, _, wake, _, _, _) = s.hero {
                    TimeSheet(zone: s.zone, at: at, planned: planned ?? at, wake: wake) { picked in
                        showTime = false
                        model.act("set", "set", key: key, at: picked, done: "Shutdown set for \(picked.clock(s.zone))")
                    }
                    .presentationDetents([.large])
                }
            }
            .sheet(isPresented: $showWake) {
                if let s = model.status {
                    switch s.hero {
                    case let .asleep(_, wakeKey, wake, wakePlanned):
                        if let wakeKey, let wake {
                            WakeSheet(zone: s.zone, at: wake, planned: wakePlanned ?? wake, after: nil) { picked in
                                showWake = false
                                model.act("set_wake", "set_wake", key: wakeKey, at: picked, done: "Wake-up set for \(picked.clock(s.zone))")
                            } reset: {
                                showWake = false
                                model.act("reset_wake", "reset_wake", key: wakeKey, done: "Wake-up back to usual time")
                            }
                            .presentationDetents([.large])
                        }
                    case let .scheduled(_, at, _, wakeKey, wake, wakePlanned, _, _):
                        if let wakeKey, let wake {
                            WakeSheet(zone: s.zone, at: wake, planned: wakePlanned ?? wake, after: at) { picked in
                                showWake = false
                                model.act("set_wake", "set_wake", key: wakeKey, at: picked, done: "Wake-up set for \(picked.clock(s.zone))")
                            } reset: {
                                showWake = false
                                model.act("reset_wake", "reset_wake", key: wakeKey, done: "Wake-up back to usual time")
                            }
                            .presentationDetents([.large])
                        }
                    default:
                        EmptyView()
                    }
                }
            }
            .overlay(alignment: .bottom) { toast }
        }
    }

    private var liveBadge: some View {
        let online = model.error == nil && model.updated != nil
        return HStack(spacing: 6) {
            Circle().fill(online ? Color.good : .secondary).frame(width: 7, height: 7)
            Text(online ? "Live" + (model.status?.version.map { " · \($0)" } ?? "") : model.status != nil ? "Offline · last known state" : "Connecting…")
                .font(.caption.weight(.medium)).foregroundStyle(.secondary)
        }
    }

    @ViewBuilder private var toast: some View {
        if let t = model.toast {
            Text(t)
                .font(.subheadline.weight(.semibold))
                .padding(.horizontal, 18).padding(.vertical, 12)
                .background(.regularMaterial, in: Capsule())
                .padding(.bottom, 12)
                .transition(.move(edge: .bottom).combined(with: .opacity))
                .task(id: t) {
                    try? await Task.sleep(for: .seconds(2.5))
                    guard !Task.isCancelled else { return }
                    withAnimation { model.toast = nil }
                }
        }
    }

    @ViewBuilder
    private func content(_ status: Status, now: Date) -> some View {
        let hero = status.hero
        HeroCard(status: status, hero: hero, now: now)
        if case .needsAttention = hero, let job = status.job, job.dismissible == true, let key = job.key {
            ActionButton(icon: "checkmark", title: model.busy == "dismiss" ? "Working…" : "Dismiss", enabled: model.busy == nil) {
                model.act("dismiss", "dismiss", key: key, done: "Dismissed")
            }
        }
        if let skipped = status.skippedTonight(now: now) {
            SkippedBanner(at: parseTime(skipped.at), zone: status.zone, busy: model.busy != nil) {
                model.act("unskip", "unskip", key: skipped.key, done: "Tonight's shutdown is back on")
            }
        }
        if case let .scheduled(key, _, planned, wakeKey, wake, wakePlanned, _, _) = hero {
            controls(status, hero: hero, key: key, planned: planned, wakeKey: wakeKey, wake: wake, wakePlanned: wakePlanned)
        }
        if case let .asleep(_, wakeKey, wake, wakePlanned) = hero, let wakeKey {
            asleepControls(status, wakeKey: wakeKey, wake: wake, wakePlanned: wakePlanned)
        }
        Tiles(status: status)
        ForEach(status.climate ?? []) { device in
            CoolerTile(
                device: device,
                zone: status.zone,
                now: now,
                busy: model.busy != nil,
                send: { cmd in model.climateCommand(id: device.id, name: device.name, command: cmd) },
                openTimer: { timerDevice = device },
                openRule: { ruleDevice = device }
            )
        }
        if let r = status.routine, !r.id.isEmpty {
            ScheduleTile(routine: r, disabled: model.busy != nil) { showSchedule = true }
        }
        if let o = status.outage, !o.id.isEmpty {
            OutageTile(outage: o, masterArmed: status.armed ?? false, disabled: model.busy != nil) { showOutage = true }
        }
        LastRun(status: status)
    }

    @ViewBuilder
    private func asleepControls(_ status: Status, wakeKey: String, wake: Date?, wakePlanned: Date?) -> some View {
        let zone = status.zone
        let moved = wake != nil && wakePlanned != nil && abs(wake!.timeIntervalSince(wakePlanned!)) > 30
        VStack(spacing: 10) {
            HoldButton(
                title: model.busy == "wake_now" ? "Starting…" : "Hold to wake up now",
                icon: "sun.max.fill",
                tint: .warn,
                confirmTitle: "Wake up now?",
                confirmAction: "Wake up",
                enabled: model.busy == nil
            ) {
                model.act("wake_now", "wake_now", key: wakeKey, done: "Waking up the rack")
            }
            if wake != nil {
                ActionButton(icon: "clock", title: model.busy == "set_wake" ? "Working…" : "Change wake time", enabled: model.busy == nil) {
                    showWake = true
                }
            }
            if moved, let wakePlanned {
                ActionButton(icon: "clock.arrow.circlepath", title: "Back to \(wakePlanned.clock(zone))", enabled: model.busy == nil) {
                    model.act("reset_wake", "reset_wake", key: wakeKey, done: "Wake-up back to usual time")
                }
            }
        }
    }

    @ViewBuilder
    private func controls(_ status: Status, hero: Hero, key: String, planned: Date?, wakeKey: String?, wake: Date?, wakePlanned: Date?) -> some View {
        let zone = status.zone
        let (early, delayed): (Bool, Bool) = {
            guard case let .scheduled(_, at, p, _, _, _, _, _) = hero, let p else { return (false, false) }
            return (at < p.addingTimeInterval(-30), at > p.addingTimeInterval(30))
        }()
        VStack(spacing: 10) {
            HoldButton(title: model.busy == "now" ? "Starting…" : "Hold to shut down now", enabled: model.busy == nil) {
                model.act("now", "now", key: key, done: "Shutting down in a minute")
            }
            HStack(spacing: 10) {
                ActionButton(icon: "clock", title: model.busy == "set" ? "Working…" : "Change time", enabled: model.busy == nil) { showTime = true }
                ActionButton(icon: "forward.end", title: model.busy == "skip" ? "Working…" : "Skip tonight", enabled: model.busy == nil) { confirmSkip = true }
            }
            if wakeKey != nil, let wake {
                let wakeMoved = wakePlanned.map { abs(wake.timeIntervalSince($0)) > 30 } ?? false
                ActionButton(icon: "sun.max", title: model.busy == "set_wake" ? "Working…" : "Wake time · \(wake.clock(zone))" + (wakeMoved ? " (custom)" : ""), enabled: model.busy == nil) {
                    showWake = true
                }
            }
            if early || delayed, let planned {
                ActionButton(icon: "clock.arrow.circlepath", title: "Back to \(planned.clock(zone))", enabled: model.busy == nil) {
                    if early { model.act("reset", "reset", key: key, done: "Back to the usual time") }
                    else { model.act("reset", "set", key: key, at: planned, done: "Back to the usual time") }
                }
                .transition(.opacity.combined(with: .scale(scale: 0.95)))
            }
        }
        .confirmationDialog("Skip tonight?", isPresented: $confirmSkip, titleVisibility: .visible) {
            Button("Skip tonight", role: .destructive) { model.act("skip", "skip", key: key, done: "Skipped tonight") }
        } message: {
            Text("The rack stays on tonight and the usual routine continues tomorrow.")
        }
    }
}

struct HeroCard: View {
    var status: Status
    var hero: Hero
    var now: Date

    var body: some View {
        let zone = status.zone
        ZStack(alignment: .topLeading) {
            background
            if hero.kind == "scheduled" || hero.kind == "asleep" { Stars() }
            VStack(alignment: .leading, spacing: 6) {
                switch hero {
                case let .scheduled(_, at, planned, _, wake, wakePlanned, warning, dryRun):
                    HStack(spacing: 8) {
                        Image(systemName: warning ? "exclamationmark.triangle.fill" : "moon.fill").foregroundStyle(warning ? Color.white : Color.moon)
                        Text(warning ? "Shutting down soon" : "\(at.day(zone, now: now)) the rack sleeps at").foregroundStyle(.white.opacity(0.75))
                    }
                    .font(.subheadline.weight(.semibold))
                    Text(at.clock(zone))
                        .font(.system(size: 76, weight: .semibold, design: .rounded))
                        .monospacedDigit()
                        .contentTransition(.numericText())
                    Text(at > now ? "in " + human(at.timeIntervalSince(now)) : "Waiting for an update")
                        .font(.title2.weight(.semibold)).monospacedDigit()
                        .contentTransition(.numericText())
                    HStack(spacing: 8) {
                        if let planned, at < planned.addingTimeInterval(-30) { Chip("Early") }
                        if let planned, at > planned.addingTimeInterval(30) { Chip("Delayed") }
                        if let wake {
                            let tag = wakePlanned.flatMap { wake < $0.addingTimeInterval(-30) ? " · early" : wake > $0.addingTimeInterval(30) ? " · later" : nil } ?? ""
                            Chip("Wakes \(wake.clock(zone))\(tag)")
                        }
                        if dryRun { Chip("Dry run") }
                    }.padding(.top, 6)
                    if dryRun {
                        Text("Automation is not armed, so nothing powers off.").font(.footnote).foregroundStyle(.white.opacity(0.75))
                    }
                case let .shuttingDown(done, total, dryRun):
                    Text("Shutting down").font(.system(size: 40, weight: .semibold, design: .rounded))
                    ProgressView(value: total == 0 ? 0 : Double(done), total: Double(max(total, 1))).tint(.white)
                    Text("\(done) of \(total) steps" + (dryRun ? " · dry run" : "")).foregroundStyle(.white.opacity(0.75))
                case let .wakingUp(done, total):
                    Image(systemName: "sun.max.fill").font(.title2)
                    Text("Starting up").font(.system(size: 40, weight: .semibold, design: .rounded))
                    ProgressView(value: Double(done), total: Double(max(total, 1))).tint(.white)
                    Text("Starting hosts · \(done) of \(total) steps").foregroundStyle(.white.opacity(0.75))
                case let .asleep(since, _, wake, wakePlanned):
                    Image(systemName: "moon.fill").font(.title2).foregroundStyle(Color.moon)
                    Text("Asleep").font(.system(size: 64, weight: .semibold, design: .rounded))
                    if let wake {
                        Text(wake > now ? "Wakes at \(wake.clock(zone)) · in \(human(wake.timeIntervalSince(now)))" : "Waiting for wake status").font(.headline).monospacedDigit()
                        if let wakePlanned, abs(wake.timeIntervalSince(wakePlanned)) > 30 {
                            Chip(wake < wakePlanned ? "Early wake" : "Later wake").padding(.top, 4)
                        }
                    }
                    if let since { Text("Off since \(since.clock(zone))").foregroundStyle(.white.opacity(0.7)) }
                case let .needsAttention(summary):
                    Image(systemName: "exclamationmark.triangle.fill").font(.title2)
                    Text("Needs attention").font(.system(size: 36, weight: .semibold, design: .rounded))
                    Text(summary).foregroundStyle(.white.opacity(0.85)).fixedSize(horizontal: false, vertical: true)
                case .noRoutine:
                    Text("No routine").font(.system(size: 36, weight: .semibold, design: .rounded))
                    Text("Set up the nightly routine in RackPilot on your computer.").foregroundStyle(.white.opacity(0.8))
                }
            }
            .foregroundStyle(.white)
            .padding(24)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
        .clipShape(RoundedRectangle(cornerRadius: 30, style: .continuous))
        .shadow(color: .black.opacity(0.18), radius: 16, y: 8)
        .animation(.smooth, value: hero.kind)
    }

    @ViewBuilder private var background: some View {
        switch hero {
        case let .scheduled(_, _, _, _, _, _, warning, _): warning ? Sky.warning : Sky.night
        case .shuttingDown: Sky.working
        case .wakingUp: Sky.morning
        case .asleep: Sky.asleep
        case .needsAttention: Sky.trouble
        case .noRoutine: Sky.idle
        }
    }
}

struct ScheduleTile: View {
    var routine: Routine
    var disabled: Bool
    var edit: () -> Void
    var body: some View {
        Button(action: edit) {
            HStack(spacing: 12) {
                VStack(alignment: .leading, spacing: 4) {
                    Label("Permanent schedule", systemImage: "calendar.badge.clock")
                        .font(.subheadline.weight(.semibold))
                        .foregroundStyle(.secondary)
                    Text(routine.startEnabled ? "\(routine.shutdownAt) – \(routine.startAt)" : "Shuts down at \(routine.shutdownAt)")
                        .font(.title3.weight(.semibold))
                        .monospacedDigit()
                        .foregroundStyle(.primary)
                    Text("\(routine.daysSummary)" + (routine.warningMin > 0 ? " · \(routine.warningMin) min warning" : ""))
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
                Spacer()
                Image(systemName: "chevron.right").font(.footnote.weight(.semibold)).foregroundStyle(.tertiary)
            }
            .padding(16)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(.background, in: RoundedRectangle(cornerRadius: 22, style: .continuous))
        }
        .buttonStyle(.plain)
        .disabled(disabled)
    }
}

struct OutageTile: View {
    var outage: OutageConfig
    var masterArmed: Bool
    var disabled: Bool
    var edit: () -> Void
    var body: some View {
        let live = outage.armed && masterArmed
        Button(action: edit) {
            HStack(spacing: 12) {
                VStack(alignment: .leading, spacing: 4) {
                    HStack(spacing: 8) {
                        Label("Power outage", systemImage: "bolt.shield")
                            .font(.subheadline.weight(.semibold))
                            .foregroundStyle(.secondary)
                        Text(live ? "Armed" : "Off")
                            .font(.caption2.weight(.semibold))
                            .padding(.horizontal, 7).padding(.vertical, 2)
                            .background((live ? Color.good : Color.warn).opacity(0.18), in: Capsule())
                            .foregroundStyle(live ? Color.good : Color.warn)
                    }
                    Text(outage.summary)
                        .font(.subheadline.weight(.semibold))
                        .foregroundStyle(.primary)
                    Text("Wait \(outage.graceMin) min on battery" + (outage.recoveryMode == "remain_off" ? "" : " · \(outage.recoveryStableMin) min steady mains"))
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
                Spacer()
                Image(systemName: "chevron.right").font(.footnote.weight(.semibold)).foregroundStyle(.tertiary)
            }
            .padding(16)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(.background, in: RoundedRectangle(cornerRadius: 22, style: .continuous))
        }
        .buttonStyle(.plain)
        .disabled(disabled)
    }
}

struct Chip: View {
    var text: String
    init(_ text: String) { self.text = text }
    var body: some View {
        Text(text).font(.caption.weight(.semibold)).padding(.horizontal, 10).padding(.vertical, 5)
            .background(.white.opacity(0.16), in: Capsule())
    }
}

/// Press and hold for 1.2 seconds; letting go early cancels.
struct HoldButton: View {
    var title: String
    var icon: String = "power"
    var tint: Color = .bad
    var confirmTitle: String = "Shut down now?"
    var confirmAction: String = "Shut down"
    var enabled: Bool
    var action: () -> Void
    @State private var progress: CGFloat = 0
    @State private var holding = false
    @State private var confirm = false

    var body: some View {
        ZStack(alignment: .leading) {
            RoundedRectangle(cornerRadius: 20, style: .continuous).fill(tint.opacity(enabled ? 0.16 : 0.08))
            GeometryReader { g in
                RoundedRectangle(cornerRadius: 20, style: .continuous).fill(tint.opacity(0.9)).frame(width: g.size.width * progress)
            }
            Label(title, systemImage: icon)
                .font(.headline)
                .foregroundStyle(progress > 0.45 ? Color.white : tint)
                .frame(maxWidth: .infinity)
        }
        .frame(height: 64)
        .clipShape(RoundedRectangle(cornerRadius: 20, style: .continuous))
        .scaleEffect(1 - 0.03 * progress)
        .contentShape(Rectangle())
        .onLongPressGesture(minimumDuration: 1.2, maximumDistance: 40) {
            action()
            withAnimation(.easeOut(duration: 0.3)) { progress = 0 }
        } onPressingChanged: { pressing in
            guard enabled else { return }
            holding = pressing
            if pressing {
                withAnimation(.linear(duration: 1.2)) { progress = 1 }
            } else {
                withAnimation(.easeOut(duration: 0.25)) { progress = 0 }
            }
        }
        .disabled(!enabled)
        .sensoryFeedback(.impact(weight: .medium), trigger: holding) { _, new in new }
        .accessibilityLabel(confirmAction)
        .accessibilityHint("Opens a confirmation dialog")
        .accessibilityAction { if enabled { confirm = true } }
        .confirmationDialog(confirmTitle, isPresented: $confirm, titleVisibility: .visible) {
            Button(confirmAction, role: tint == .bad ? .destructive : nil) { if enabled { action() } }
        }
    }
}

struct ActionButton: View {
    var icon: String
    var title: String
    var enabled: Bool
    var action: () -> Void
    var body: some View {
        Button(action: action) {
            Label(title, systemImage: icon).font(.headline).frame(maxWidth: .infinity, minHeight: 56)
        }
        .buttonStyle(.bordered)
        .buttonBorderShape(.roundedRectangle(radius: 18))
        .tint(.accentColor)
        .disabled(!enabled)
    }
}

struct SkippedBanner: View {
    var at: Date?
    var zone: TimeZone
    var busy: Bool
    var undo: () -> Void
    var body: some View {
        HStack(spacing: 12) {
            Image(systemName: "forward.end.fill").foregroundStyle(.tint)
            VStack(alignment: .leading) {
                Text("Skipped tonight").font(.subheadline.weight(.semibold))
                Text("The \(at?.clock(zone) ?? "") shutdown won't run.").font(.caption).foregroundStyle(.secondary)
            }
            Spacer()
            Button("Undo", systemImage: "arrow.uturn.backward", action: undo).disabled(busy)
        }
        .padding(16)
        .background(.background, in: RoundedRectangle(cornerRadius: 20, style: .continuous))
    }
}

struct Tile<Content: View>: View {
    var icon: String
    var title: String
    @ViewBuilder var content: Content
    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            Label(title, systemImage: icon).font(.subheadline.weight(.semibold)).foregroundStyle(.secondary)
            content
        }
        .padding(16)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .background(.background, in: RoundedRectangle(cornerRadius: 22, style: .continuous))
    }
}

struct Tiles: View {
    var status: Status
    var body: some View {
        HStack(spacing: 10) {
            Tile(icon: "server.rack", title: "Hosts") {
                if (status.hosts ?? []).isEmpty { Text("—").font(.title2) }
                ForEach(status.hosts ?? []) { h in
                    HStack(spacing: 8) {
                        Circle().fill(stateColor(h.state)).frame(width: 8, height: 8)
                        Text(h.name).lineLimit(1)
                        Spacer(minLength: 4)
                        Text(h.state).font(.caption2).foregroundStyle(.secondary)
                    }
                }
            }
            Tile(icon: "shippingbox", title: "Guests") {
                Text("\(status.guests?.running ?? 0)").font(.system(.title, design: .rounded).weight(.semibold)).monospacedDigit().contentTransition(.numericText())
                Text("of \(status.guests?.total ?? 0) running").font(.caption).foregroundStyle(.secondary)
            }
        }
        .fixedSize(horizontal: false, vertical: true)
        if let u = status.ups {
            Tile(icon: "minus.plus.batteryblock", title: (u.name ?? "").isEmpty ? "UPS" : u.name!) {
                HStack(alignment: .bottom, spacing: 18) {
                    stat(u.charge.map { "\(Int($0.rounded()))%" } ?? "—", "charge")
                    stat(u.loadW.map { "\(Int($0.rounded())) W" } ?? u.loadPct.map { "\(Int($0.rounded()))%" } ?? "—", "load")
                    stat(u.runtimeS.map { human($0) } ?? "—", "runtime")
                }
                let (text, color): (String, Color) = (u.stale ?? false) ? ("No recent reading", .warn)
                    : (u.onBattery ?? false) ? ((u.lowBattery ?? false) ? "On battery · low" : "On battery", .bad)
                    : (u.online ?? false) ? ("On mains power", .good) : ("Unknown", .warn)
                HStack(spacing: 8) {
                    Circle().fill(color).frame(width: 8, height: 8)
                    Text(text).font(.caption).foregroundStyle(.secondary)
                }.padding(.top, 4)
            }
        }
    }

    private func stat(_ value: String, _ label: String) -> some View {
        VStack(alignment: .leading) {
            Text(value).font(.title3.weight(.semibold)).monospacedDigit()
            Text(label).font(.caption2).foregroundStyle(.secondary)
        }
    }
}

struct CoolerTile: View {
    var device: ClimateDevice
    var zone: TimeZone
    var now: Date
    var busy: Bool
    var send: (String) -> Void
    var openTimer: () -> Void
    var openRule: () -> Void

    private func energy(_ wh: Double?) -> String {
        guard let wh else { return "—" }
        return wh >= 1000 ? String(format: "%.2f kWh", wh / 1000) : "\(Int(wh.rounded())) Wh"
    }

    private func fmtTemp(_ v: Double) -> String {
        v.truncatingRemainder(dividingBy: 1) == 0 ? "\(Int(v))" : String(format: "%.1f", v)
    }

    var body: some View {
        let on = device.on == true
        let statusText = !device.reachable ? "Unreachable" : on ? "On" : "Off"
        let statusColor: Color = !device.reachable ? .bad : on ? .good : .secondary
        let runUntil = parseTime(device.runUntil)
        let minUntil = parseTime(device.minOnUntil)
        let pauseUntil = parseTime(device.autoPausedUntil)
        let coolUntil = parseTime(device.minOffUntil)
        let timedActive = runUntil != nil && runUntil! > now
        let timerText: String = {
            if let d = runUntil, d > now { return human(d.timeIntervalSince(now)) }
            if let d = minUntil, d > now { return human(d.timeIntervalSince(now)) }
            if let d = pauseUntil, d > now { return human(d.timeIntervalSince(now)) }
            if let d = coolUntil, d > now { return human(d.timeIntervalSince(now)) }
            return "Ready"
        }()
        let timerLabel: String = {
            if let d = runUntil, d > now { return "off at \(d.clock(zone))" }
            if let d = minUntil, d > now { return "min run left" }
            if let d = pauseUntil, d > now { return "auto paused" }
            if let d = coolUntil, d > now { return "cooldown" }
            if let hi = device.onAboveC, let lo = device.offAtOrBelowC {
                return ">\(fmtTemp(hi))° / ≤\(fmtTemp(lo))°"
            }
            return "auto"
        }()
        let modeTag = (device.mode == "off" && pauseUntil != nil && pauseUntil! > now) ? "Paused"
            : timedActive ? "Timed run"
            : (device.mode == "on" && minUntil != nil && minUntil! > now) ? "Manual on" : "Auto"
        let autoArmed = device.autoArmed == true
        let autoLive = autoArmed && (device.automationArmed ?? true)
        let autoText = autoLive
            ? "Automatic: turns on above \(fmtTemp(device.onAboveC ?? 32)) °C"
            : autoArmed
                ? "Automatic: master switch off (>\(fmtTemp(device.onAboveC ?? 32)) °C)"
                : "Automatic: off"

        Tile(icon: "snowflake", title: device.name) {
            HStack(spacing: 8) {
                Text(statusText)
                    .font(.caption2.weight(.semibold))
                    .padding(.horizontal, 8).padding(.vertical, 3)
                    .background(statusColor.opacity(0.18), in: Capsule())
                    .foregroundStyle(statusColor)
                Text(modeTag)
                    .font(.caption2.weight(.semibold))
                    .padding(.horizontal, 8).padding(.vertical, 3)
                    .background(Color.secondary.opacity(0.14), in: Capsule())
                    .foregroundStyle(.secondary)
                if let m = device.model, !m.isEmpty {
                    Text(m).font(.caption2).foregroundStyle(.secondary)
                }
                Spacer()
                if device.canConfigure == true {
                    Button(action: openRule) {
                        Image(systemName: "slider.horizontal.3").font(.subheadline)
                    }
                    .accessibilityLabel("Cooler rule settings")
                    .disabled(busy)
                }
            }
            HStack(spacing: 6) {
                Circle().fill(autoLive ? Color.good : autoArmed ? Color.warn : .secondary).frame(width: 7, height: 7)
                Text(autoText).font(.caption.weight(.medium)).foregroundStyle(autoLive ? .primary : .secondary)
            }
            if let h = device.health, h != "ok", let hr = device.healthReason, !hr.isEmpty {
                HStack(spacing: 6) {
                    Image(systemName: "exclamationmark.triangle.fill")
                        .foregroundStyle(h == "critical" ? Color.bad : Color.warn)
                    Text(hr).font(.caption).foregroundStyle(h == "critical" ? Color.bad : Color.warn)
                }
                .padding(.top, 2)
            }
            HStack(alignment: .bottom, spacing: 18) {
                stat(device.temperatureC.map { String(format: "%.1f °C", $0) } ?? "—", "rack air")
                stat(device.powerW.map { "\(Int($0.rounded())) W" } ?? "—", "power")
                stat(timerText, timerLabel)
            }
            .padding(.top, 2)
            if device.todayWh != nil || device.monthWh != nil {
                Text("Today \(energy(device.todayWh)) · Month \(energy(device.monthWh))")
                    .font(.caption2).foregroundStyle(.secondary)
            }
            if let r = device.reason, !r.isEmpty {
                Text(r).font(.caption).foregroundStyle(.secondary)
            }
            if device.canControl {
                HStack(spacing: 8) {
                    cmdButton("On", active: device.reachable && on && device.mode == "on" && !timedActive) { send("on") }
                    cmdButton("Off", active: device.reachable && !on && device.mode == "off") { send("off") }
                    cmdButton("Auto", active: device.mode == "auto" && (pauseUntil == nil || pauseUntil! <= now)) { send("auto") }
                }
                .padding(.top, 4)
                if device.canRunTimer == true || device.canConfigure == true {
                    HStack(spacing: 8) {
                        if device.canRunTimer == true {
                            Button {
                                openTimer()
                            } label: {
                                Label("Turn on for…", systemImage: "timer")
                                    .font(.caption.weight(.semibold))
                                    .frame(maxWidth: .infinity)
                            }
                            .buttonStyle(.bordered)
                            .controlSize(.small)
                            .disabled(busy)
                        }
                        if device.canConfigure == true {
                            Button {
                                openRule()
                            } label: {
                                Label("Rule", systemImage: "slider.horizontal.3")
                                    .font(.caption.weight(.semibold))
                                    .frame(maxWidth: .infinity)
                            }
                            .buttonStyle(.bordered)
                            .controlSize(.small)
                            .disabled(busy)
                        }
                    }
                }
            }
        }
    }

    private func stat(_ value: String, _ label: String) -> some View {
        VStack(alignment: .leading) {
            Text(value).font(.title3.weight(.semibold)).monospacedDigit()
            Text(label).font(.caption2).foregroundStyle(.secondary)
        }
    }

    @ViewBuilder
    private func cmdButton(_ title: String, active: Bool, action: @escaping () -> Void) -> some View {
        if active {
            Button(title, action: action)
                .buttonStyle(.borderedProminent)
                .controlSize(.small)
                .frame(maxWidth: .infinity)
                .disabled(busy)
        } else {
            Button(title, action: action)
                .buttonStyle(.bordered)
                .controlSize(.small)
                .frame(maxWidth: .infinity)
                .disabled(busy)
        }
    }
}

struct LastRun: View {
    var status: Status
    var body: some View {
        if let last = status.last {
            let zone = status.zone
            Tile(icon: "clock.arrow.circlepath", title: "Last run") {
                HStack(spacing: 8) {
                    Circle().fill(last.state == "completed" ? Color.good : last.state == "cancelled" ? .secondary : .bad).frame(width: 8, height: 8)
                    Text("\(last.kind.capitalized) \(last.state)" + (parseTime(last.finishedAt).map { " · \($0.day(zone).lowercased()) \($0.clock(zone))" } ?? "") + ((last.dryRun ?? false) ? " · dry run" : ""))
                }
                if let s = last.summary, !s.isEmpty { Text(s).font(.caption).foregroundStyle(.secondary) }
            }
        }
    }
}
