import Foundation

/// Parses a Go time (RFC 3339 with up to nine fractional digits). The zero time is nil.
func parseTime(_ s: String?) -> Date? {
    guard var s, !s.isEmpty, !s.hasPrefix("0001-") else { return nil }
    if let dot = s.firstIndex(of: "."), let end = s[dot...].firstIndex(where: { $0 == "Z" || $0 == "+" || $0 == "-" }) {
        s.removeSubrange(dot..<end)
    }
    let f = ISO8601DateFormatter()
    f.formatOptions = [.withInternetDateTime]
    return f.date(from: s)
}

struct Occurrence: Codable, Equatable {
    var key: String
    var at: String
    var planned: String?
    var wakeKey: String?
    var wakeAt: String?
    var wakePlanned: String?
}

struct Routine: Codable, Equatable {
    var id: String = ""
    var name: String = ""
    var armed: Bool = false
    var shutdownAt: String = ""
    var startAt: String = ""
    var startEnabled: Bool = false
    var warningMin: Int = 0
    var days: [Bool] = []
    var next: Occurrence?
    var skipped: [Occurrence] = []

    init() {}
    init(from d: Decoder) throws {
        let c = try d.container(keyedBy: CodingKeys.self)
        id = try c.decodeIfPresent(String.self, forKey: .id) ?? ""
        name = try c.decodeIfPresent(String.self, forKey: .name) ?? ""
        armed = try c.decodeIfPresent(Bool.self, forKey: .armed) ?? false
        shutdownAt = try c.decodeIfPresent(String.self, forKey: .shutdownAt) ?? ""
        startAt = try c.decodeIfPresent(String.self, forKey: .startAt) ?? ""
        startEnabled = try c.decodeIfPresent(Bool.self, forKey: .startEnabled) ?? false
        warningMin = try c.decodeIfPresent(Int.self, forKey: .warningMin) ?? 0
        days = try c.decodeIfPresent([Bool].self, forKey: .days) ?? []
        next = try c.decodeIfPresent(Occurrence.self, forKey: .next)
        skipped = try c.decodeIfPresent([Occurrence].self, forKey: .skipped) ?? []
    }

    var activeDays: [Bool] {
        days.count == 7 ? days : Array(repeating: true, count: 7)
    }

    var daysSummary: String {
        let d = activeDays
        let every = d.allSatisfy { $0 }
        if every { return "Every day" }
        let weekdays = !d[0] && d[1] && d[2] && d[3] && d[4] && d[5] && !d[6]
        if weekdays { return "Weekdays" }
        let weekends = d[0] && !d[1] && !d[2] && !d[3] && !d[4] && !d[5] && d[6]
        if weekends { return "Weekends" }
        let order: [(Int, String)] = [(1, "Mon"), (2, "Tue"), (3, "Wed"), (4, "Thu"), (5, "Fri"), (6, "Sat"), (0, "Sun")]
        let names = order.compactMap { d[$0.0] ? $0.1 : nil }
        return names.isEmpty ? "No days" : names.joined(separator: ", ")
    }
}

struct JobInfo: Codable, Equatable {
    var id: String
    var key: String?
    var kind: String
    var state: String
    var dryRun: Bool?
    var notBefore: String?
    var finishedAt: String?
    var total: Int?
    var done: Int?
    var failed: Int?
    var summary: String?
    var dismissible: Bool?
}

struct Asleep: Codable, Equatable {
    var since: String?
    var wakeKey: String?
    var wakeAt: String?
    var wakePlanned: String?
}

struct Host: Codable, Equatable, Identifiable {
    var id: String
    var name: String
    var state: String
}

struct Guests: Codable, Equatable {
    var running: Int = 0
    var total: Int = 0
}

struct Ups: Codable, Equatable {
    var name: String?
    var stale: Bool?
    var online: Bool?
    var onBattery: Bool?
    var lowBattery: Bool?
    var charge: Double?
    var runtimeS: Double?
    var loadPct: Double?
    var loadW: Double?
}

struct OutageConfig: Codable, Equatable {
    var id: String = ""
    var name: String = ""
    var armed: Bool = false
    var graceMin: Int = 5
    var minChargePct: Int = 60
    var minRuntimeMin: Int = 15
    var maxOutageMin: Int = 10
    var cancelIfMainsReturns: Bool = true
    var recoveryMode: String = "previous"
    var recoveryStableMin: Int = 5
    var minRechargePct: Int = 50

    var summary: String {
        let down = "Below \(minChargePct)% or \(minRuntimeMin) min"
        let up = recoveryMode == "remain_off" ? "stays off" : "auto-starts at \(minRechargePct)%"
        return "\(down) · \(up)"
    }
}

struct AlertRoutes: Codable, Equatable {
    var warning: Bool?
    var shutdown: Bool?
    var startup: Bool?
    var failure: Bool?

    func allows(_ job: JobInfo) -> Bool {
        guard job.dryRun != true else { return false }
        switch job.state {
        case "blocked", "failed", "aborted": return failure != false
        case "completed": return (job.kind == "shutdown" && shutdown != false) || (job.kind == "startup" && startup != false)
        default: return false
        }
    }

    var description: String {
        var names = [String]()
        if warning != false { names.append("shutdown warnings") }
        if shutdown != false { names.append("shutdown results") }
        if startup != false { names.append("startup results") }
        if failure != false { names.append("failures and blocked jobs") }
        return names.isEmpty ? "none" : names.joined(separator: ", ")
    }
}

struct ClimateDevice: Codable, Equatable, Identifiable {
    var id: String
    var name: String
    var model: String?
    var on: Bool?
    var mode: String?
    var reachable: Bool = false
    var canControl: Bool = false
    var powerW: Double?
    var todayWh: Double?
    var monthWh: Double?
    var temperatureC: Double?
    var temperatureAt: String?
    var onAboveC: Double?
    var offAtOrBelowC: Double?
    var minOnSec: Int?
    var onSince: String?
    var minOnUntil: String?
    var runUntil: String?
    var autoPausedUntil: String?
    var minOffUntil: String?
    var reason: String?
    var health: String?
    var healthReason: String?
    var sampledAt: String?
    var canRunTimer: Bool?
    var canConfigure: Bool?
    var autoArmed: Bool?
    var automationArmed: Bool?
    var temperatureStale: Bool?
}

struct Status: Codable, Equatable {
    var alerts: AlertRoutes?
    var routes: AlertRoutes { alerts ?? AlertRoutes() }
    var serverTime: String?
    var timezone: String?
    var version: String?
    var armed: Bool?
    var maxDelayMin: Int?
    var routine: Routine?
    var job: JobInfo?
    var last: JobInfo?
    var asleep: Asleep?
    var hosts: [Host]?
    var guests: Guests?
    var ups: Ups?
    var outage: OutageConfig?
    var climate: [ClimateDevice]?

    var zone: TimeZone { timezone.flatMap(TimeZone.init(identifier:)) ?? .current }

    static func decode(_ data: Data) throws -> Status {
        let d = JSONDecoder()
        d.keyDecodingStrategy = .convertFromSnakeCase
        return try d.decode(Status.self, from: data)
    }

    func encoded() -> Data? {
        let e = JSONEncoder()
        e.keyEncodingStrategy = .convertToSnakeCase
        return try? e.encode(self)
    }
}

/// What the rack is doing, reduced to the one thing the home screen leads with.
enum Hero: Equatable {
    case scheduled(key: String, at: Date, planned: Date?, wakeKey: String?, wake: Date?, wakePlanned: Date?, warning: Bool, dryRun: Bool)
    case shuttingDown(done: Int, total: Int, dryRun: Bool)
    case wakingUp(done: Int, total: Int)
    case asleep(since: Date?, wakeKey: String?, wake: Date?, wakePlanned: Date?)
    case needsAttention(String)
    case noRoutine

    var kind: String {
        switch self {
        case .scheduled(_, _, _, _, _, _, let w, _): return w ? "warning" : "scheduled"
        case .shuttingDown: return "running"
        case .wakingUp: return "waking"
        case .asleep: return "asleep"
        case .needsAttention: return "attention"
        case .noRoutine: return "none"
        }
    }
}

extension Status {
    var hero: Hero {
        if let j = job {
            if j.state == "blocked" { return .needsAttention((j.summary ?? "").isEmpty ? "A step needs attention in RackPilot." : j.summary!) }
            if j.kind == "shutdown" && j.state == "running" { return .shuttingDown(done: j.done ?? 0, total: j.total ?? 0, dryRun: j.dryRun ?? false) }
            if j.kind == "startup" { return .wakingUp(done: j.done ?? 0, total: j.total ?? 0) }
        }
        if let a = asleep { return .asleep(since: parseTime(a.since), wakeKey: a.wakeKey, wake: parseTime(a.wakeAt), wakePlanned: parseTime(a.wakePlanned)) }
        guard let r = routine, let n = r.next, let at = parseTime(n.at) else { return .noRoutine }
        let warning = job?.kind == "shutdown" && job?.state == "pending" && job?.key == n.key
        let dry = (job?.dryRun ?? false) || !r.armed || !(armed ?? false)
        return .scheduled(key: n.key, at: at, planned: parseTime(n.planned), wakeKey: n.wakeKey, wake: parseTime(n.wakeAt), wakePlanned: parseTime(n.wakePlanned), warning: warning, dryRun: dry)
    }

    /// Tonight's shutdown skipped by the owner, if any (shown with Undo).
    func skippedTonight(now: Date = Date()) -> Occurrence? {
        let next = parseTime(routine?.next?.at)
        return routine?.skipped.first { s in
            guard let at = parseTime(s.at) else { return false }
            return at > now && (next == nil || at < next!)
        }
    }
}

extension Date {
    func clock(_ zone: TimeZone) -> String {
        let f = DateFormatter()
        f.locale = Locale(identifier: "en_GB")
        f.timeZone = zone
        f.dateFormat = "HH:mm"
        return f.string(from: self)
    }

    func day(_ zone: TimeZone, now: Date = Date()) -> String {
        var cal = Calendar(identifier: .gregorian)
        cal.timeZone = zone
        let d = cal.startOfDay(for: self), today = cal.startOfDay(for: now)
        let diff = cal.dateComponents([.day], from: today, to: d).day ?? 0
        // Within the coming night (evening to early morning) reads as tonight.
        let hour = cal.component(.hour, from: self)
        if diff == 1, cal.component(.hour, from: now) >= 17, hour < 6 { return "Tonight" }
        switch diff {
        case 0: return self > now && cal.component(.hour, from: self) >= 17 ? "Tonight" : "Today"
        case 1: return "Tomorrow"
        case -1: return "Yesterday"
        default:
            let f = DateFormatter()
            f.timeZone = zone
            f.dateFormat = "EEE d MMM"
            return f.string(from: self)
        }
    }
}

/// "1 h 52 min", "8 min", "under a minute".
func human(_ seconds: TimeInterval) -> String {
    let m = Int(seconds / 60)
    if seconds < 60 { return "under a minute" }
    let h = m / 60, r = m % 60
    if h == 0 { return "\(r) min" }
    if r == 0 { return "\(h) h" }
    return "\(h) h \(r) min"
}

/// Pairing details from the QR code or typed by hand.
struct PairLink: Equatable {
    var url: String
    var code: String
    var pin: String?

    static func validAddress(_ url: String) -> Bool {
        guard let c = URLComponents(string: url), ["https", "http"].contains(c.scheme ?? ""),
              c.host?.isEmpty == false, c.user == nil, c.password == nil,
              c.query == nil, c.fragment == nil, c.url != nil,
              !url.contains(where: { $0.isWhitespace || $0 == "\\" }) else { return false }
        return (1...65535).contains(c.port ?? 443)
    }

    /// rackpilot://pair?u=<server>&c=<code>&p=<sha256 of the TLS certificate>
    static func parse(_ text: String) -> PairLink? {
        guard let c = URLComponents(string: text.trimmingCharacters(in: .whitespacesAndNewlines)),
              c.scheme == "rackpilot", c.host == "pair" else { return nil }
        let q = Dictionary((c.queryItems ?? []).map { ($0.name, $0.value ?? "") }, uniquingKeysWith: { a, _ in a })
        guard var url = q["u"], let code = q["c"], !code.isEmpty,
              url.hasPrefix("https://") || url.hasPrefix("http://") else { return nil }
        while url.hasSuffix("/") { url.removeLast() }
        guard validAddress(url), code.range(of: "^[A-Za-z2-9]{4}-?[A-Za-z2-9]{4}$", options: .regularExpression) != nil else { return nil }
        let pin = q["p"]?.lowercased()
        if let p = pin, !url.hasPrefix("https://") || p.count != 64 || !p.allSatisfy({ $0.isHexDigit }) { return nil }
        return PairLink(url: url, code: code, pin: pin)
    }
}
