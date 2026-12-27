import XCTest
@testable import RackPilot

final class LogicTests: XCTestCase {
    let perth = TimeZone(identifier: "Australia/Perth")!

    func testParsesPairingLinks() {
        let pin = String(repeating: "a", count: 64)
        let l = PairLink.parse("rackpilot://pair?c=ABCD-EFGH&p=\(pin)&u=https%3A%2F%2F192.0.2.10%3A8787")
        XCTAssertEqual(l, PairLink(url: "https://192.0.2.10:8787", code: "ABCD-EFGH", pin: pin))
        XCTAssertNil(PairLink.parse("https://example.invalid/pair?u=x&c=y"))
        XCTAssertNil(PairLink.parse("rackpilot://pair?u=javascript%3Aalert(1)&c=y"))
        XCTAssertNil(PairLink.parse("rackpilot://pair?u=https%3A%2F%2Fa&c=y&p=short")?.pin)
    }

    func testParsesGoTimes() {
        XCTAssertEqual(parseTime("2026-12-19T21:30:00.123456789+08:00"), parseTime("2026-12-19T13:30:00Z"))
        XCTAssertNil(parseTime("0001-01-01T00:00:00Z"))
    }

    private func status(_ s: String) throws -> Status { try Status.decode(Data(s.utf8)) }

    func testHeroFollowsTheNight() throws {
        let base = #""timezone":"Australia/Perth","armed":true,"routine":{"id":"night","name":"Night","armed":true,"days":[false,true,true,true,true,true,false],"next":{"key":"k","at":"2026-12-19T21:30:00+08:00","planned":"2026-12-19T23:00:00+08:00","wake_key":"wk","wake_at":"2026-12-20T05:30:00+08:00","wake_planned":"2026-12-20T06:00:00+08:00"}}"#
        let decoded = try status("{\(base)}")
        XCTAssertEqual(decoded.routine?.daysSummary, "Weekdays")
        guard case let .scheduled(_, at, planned, wakeKey, wake, wakePlanned, warning, dry) = decoded.hero else { return XCTFail() }
        XCTAssertEqual(at.clock(perth), "21:30")
        XCTAssertEqual(planned?.clock(perth), "23:00")
        XCTAssertEqual(wakeKey, "wk")
        XCTAssertEqual(wake?.clock(perth), "05:30")
        XCTAssertEqual(wakePlanned?.clock(perth), "06:00")
        XCTAssertFalse(warning || dry)
        XCTAssertEqual(try status(#"{\#(base),"job":{"id":"j","key":"k","kind":"shutdown","state":"pending"}}"#).hero.kind, "warning")
        XCTAssertEqual(try status(#"{\#(base),"job":{"id":"j","kind":"shutdown","state":"running","total":4,"done":1}}"#).hero.kind, "running")
        let blocked = try status(#"{\#(base),"job":{"id":"j","key":"k","kind":"shutdown","state":"blocked","summary":"Not shut down: NAS.","dismissible":true}}"#)
        XCTAssertEqual(blocked.hero, .needsAttention("Not shut down: NAS."))
        XCTAssertEqual(blocked.job?.dismissible, true)
        let asleepStatus = try status(#"{\#(base),"asleep":{"since":"2026-12-19T23:05:00+08:00","wake_key":"wk","wake_at":"2026-12-20T05:00:00+08:00","wake_planned":"2026-12-20T06:00:00+08:00"}}"#)
        guard case let .asleep(_, aKey, aWake, aPlanned) = asleepStatus.hero else { return XCTFail() }
        XCTAssertEqual(aKey, "wk")
        XCTAssertEqual(aWake?.clock(perth), "05:00")
        XCTAssertEqual(aPlanned?.clock(perth), "06:00")
        XCTAssertEqual(try status(#"{"routine":{}}"#).hero, .noRoutine)
        // A cached status survives a round trip through storage.
        let s = try status(#"{\#(base),"ups":{"runtime_s":2460,"load_w":231},"outage":{"id":"d1","name":"Rack UPS","armed":true,"grace_min":5,"min_charge_pct":60,"min_runtime_min":15,"max_outage_min":10,"cancel_if_mains_returns":true,"recovery_mode":"previous","recovery_stable_min":5,"min_recharge_pct":50},"climate":[{"id":"coolzy","name":"Coolzy","model":"P110M","on":true,"mode":"on","reachable":true,"can_control":true,"can_run_timer":true,"can_configure":true,"run_until":"2026-12-20T08:00:00Z","power_w":212.4,"today_wh":850,"month_wh":12000,"temperature_c":32.4,"on_above_c":32,"off_at_or_below_c":30,"min_on_sec":14400,"auto_armed":true,"automation_armed":true,"reason":"Timed run; turns off at 16:00","health":"ok","health_reason":""}]}"#)
        XCTAssertEqual(s.outage?.summary, "Below 60% or 15 min · auto-starts at 50%")
        XCTAssertEqual(s.climate?.first?.id, "coolzy")
        XCTAssertEqual(s.climate?.first?.powerW, 212.4)
        XCTAssertEqual(s.climate?.first?.canRunTimer, true)
        XCTAssertEqual(s.climate?.first?.canConfigure, true)
        XCTAssertNotNil(parseTime(s.climate?.first?.runUntil))
        XCTAssertEqual(try Status.decode(s.encoded()!), s)
    }

    func testRoutesAndScheduledDelivery() throws {
        let s = try status(#"{"alerts":{"shutdown":false,"failure":false},"last":{"id":"j","kind":"shutdown","state":"completed"}}"#)
        var job = try XCTUnwrap(s.last)
        XCTAssertTrue(try status("{}").routes.allows(job))
        XCTAssertFalse(s.routes.allows(job))
        job.kind = "startup"
        XCTAssertTrue(s.routes.allows(job))
        job.state = "blocked"
        XCTAssertFalse(s.routes.allows(job))
        XCTAssertTrue(AlertRoutes().allows(job))
        job.dryRun = true
        XCTAssertFalse(AlertRoutes().allows(job))
        XCTAssertEqual(try Status.decode(XCTUnwrap(s.encoded())), s)
        let now = Date()
        XCTAssertTrue(Alerts.alreadyAlerted(tag: "k", delivered: nil, scheduled: "k", fire: now, now: now))
        XCTAssertFalse(Alerts.alreadyAlerted(tag: "k", delivered: nil, scheduled: "k", fire: now.addingTimeInterval(60), now: now))
        XCTAssertFalse(Alerts.alreadyAlerted(tag: "new", delivered: "old", scheduled: "old", fire: now, now: now))
        XCTAssertTrue(Alerts.alreadyAlerted(tag: "k", delivered: "k", scheduled: nil, fire: nil, now: now))
        XCTAssertNil(PairLink.parse("rackpilot://pair?u=https://example.invalid&c=ABCD-EFGH&p=short"))
        XCTAssertFalse(PairLink.validAddress("https://user@example.invalid"))
        XCTAssertFalse(PairLink.validAddress("https://example.invalid/?query"))
    }

    func testTimes() {
        let now = parseTime("2026-12-19T13:00:00Z")! // 21:00 Perth
        XCTAssertEqual(nextAt(hour: 21, minute: 30, zone: perth, now: now), parseTime("2026-12-19T13:30:00Z"))
        XCTAssertEqual(nextAt(hour: 1, minute: 0, zone: perth, now: now), parseTime("2026-12-19T17:00:00Z"))
        XCTAssertEqual(human(112 * 60), "1 h 52 min")
        XCTAssertEqual(human(20), "under a minute")
        XCTAssertEqual(parseTime("2026-12-19T16:06:00Z")!.day(perth, now: now), "Tonight")
        XCTAssertEqual(parseTime("2026-12-19T17:00:00Z")!.day(perth, now: parseTime("2026-12-19T16:30:00Z")!), "Today")
        XCTAssertEqual(parseTime("2026-12-19T22:00:00Z")!.day(perth, now: now), "Tomorrow")
        XCTAssertEqual(parseTime("2026-12-19T02:00:00Z")!.day(perth, now: now), "Today")
    }
}
