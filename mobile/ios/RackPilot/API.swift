import CryptoKit
import Foundation
import Security

struct APIError: LocalizedError {
    var message: String
    var unauthorized = false
    var errorDescription: String? { message }
}

/// Trusts a controller's self-signed certificate only when its SHA-256 matches
/// the pin from pairing. Without a pin the system trust store decides.
final class PinDelegate: NSObject, URLSessionTaskDelegate {
    let pin: String?
    /// Filled when capturing a certificate for manual pairing.
    var presented: String?
    let capture: Bool

    init(pin: String?, capture: Bool = false) {
        self.pin = pin
        self.capture = capture
    }

    func urlSession(_ session: URLSession, task: URLSessionTask, willPerformHTTPRedirection response: HTTPURLResponse,
                    newRequest request: URLRequest, completionHandler: @escaping (URLRequest?) -> Void) {
        completionHandler(nil)
    }

    func urlSession(_ session: URLSession, didReceive challenge: URLAuthenticationChallenge,
                    completionHandler: @escaping (URLSession.AuthChallengeDisposition, URLCredential?) -> Void) {
        guard challenge.protectionSpace.authenticationMethod == NSURLAuthenticationMethodServerTrust,
              let trust = challenge.protectionSpace.serverTrust else {
            completionHandler(.performDefaultHandling, nil)
            return
        }
        guard let chain = SecTrustCopyCertificateChain(trust) as? [SecCertificate], let leaf = chain.first else {
            completionHandler(.cancelAuthenticationChallenge, nil)
            return
        }
        let digest = SHA256.hash(data: SecCertificateCopyData(leaf) as Data).map { String(format: "%02x", $0) }.joined()
        if capture {
            presented = digest
            completionHandler(.cancelAuthenticationChallenge, nil)
        } else if let pin {
            completionHandler(digest == pin ? .useCredential : .cancelAuthenticationChallenge, digest == pin ? URLCredential(trust: trust) : nil)
        } else {
            completionHandler(.performDefaultHandling, nil)
        }
    }
}

struct API {
    var base: String
    var token: String?
    var pin: String?

    private func session(_ delegate: PinDelegate) -> URLSession {
        let c = URLSessionConfiguration.ephemeral
        c.timeoutIntervalForRequest = 20
        c.timeoutIntervalForResource = 30
        c.waitsForConnectivity = false
        return URLSession(configuration: c, delegate: delegate, delegateQueue: nil)
    }

    private func call(_ method: String, _ path: String, _ body: [String: Any]? = nil) async throws -> Data {
        guard let url = URL(string: "\(base)/api/v1/mobile/\(path)") else { throw APIError(message: "Invalid controller address") }
        var req = URLRequest(url: url)
        req.httpMethod = method
        req.setValue("application/json", forHTTPHeaderField: "Accept")
        if let token { req.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization") }
        if let body {
            req.setValue("application/json", forHTTPHeaderField: "Content-Type")
            req.httpBody = try JSONSerialization.data(withJSONObject: body)
        }
        let s = session(PinDelegate(pin: pin))
        defer { s.finishTasksAndInvalidate() }
        let data: Data, res: URLResponse
        do {
            (data, res) = try await s.data(for: req)
        } catch let e as URLError where e.code == .cancelled || e.code == .serverCertificateUntrusted || e.code == .secureConnectionFailed {
            throw APIError(message: "The controller's certificate does not match this pairing. Pair again from RackPilot.")
        } catch {
            throw APIError(message: "Can't reach RackPilot. Are you on your home network?")
        }
        let code = (res as? HTTPURLResponse)?.statusCode ?? 0
        guard (200..<300).contains(code) else {
            let msg = (try? JSONSerialization.jsonObject(with: data) as? [String: Any])?["error"] as? String
            throw APIError(message: msg ?? "RackPilot answered \(code)", unauthorized: code == 401)
        }
        return data
    }

    func pair(code: String, name: String) async throws -> String {
        let data = try await call("POST", "pair", ["code": code, "name": name, "platform": "ios"])
        guard let token = (try JSONSerialization.jsonObject(with: data) as? [String: Any])?["token"] as? String, !token.isEmpty else {
            throw APIError(message: "Unexpected answer from RackPilot")
        }
        return token
    }

    func status() async throws -> Status { try Status.decode(try await call("GET", "status")) }

    func routine(_ action: String, key: String, at: Date? = nil, minutes: Int? = nil) async throws -> Status {
        var body: [String: Any] = ["action": action, "key": key]
        if let at { body["at"] = ISO8601DateFormatter().string(from: at) }
        if let minutes { body["minutes"] = minutes }
        return try Status.decode(try await call("POST", "routine", body))
    }

    func schedule(shutdownAt: String, startAt: String, startEnabled: Bool, days: [Bool], warningMin: Int) async throws -> Status {
        let body: [String: Any] = [
            "shutdown_at": shutdownAt,
            "start_at": startAt,
            "start_enabled": startEnabled,
            "days": days,
            "warning_min": warningMin,
        ]
        return try Status.decode(try await call("POST", "schedule", body))
    }

    func outage(_ cfg: OutageConfig) async throws -> Status {
        let body: [String: Any] = [
            "grace_min": cfg.graceMin,
            "min_charge_pct": cfg.minChargePct,
            "min_runtime_min": cfg.minRuntimeMin,
            "cancel_if_mains_returns": cfg.cancelIfMainsReturns,
            "recovery_mode": cfg.recoveryMode,
            "recovery_stable_min": cfg.recoveryStableMin,
            "min_recharge_pct": cfg.minRechargePct,
        ]
        return try Status.decode(try await call("POST", "outage", body))
    }

    func climate(id: String, command: String, runSec: Int? = nil) async throws -> Status {
        var body: [String: Any] = ["id": id, "command": command]
        if let runSec, runSec > 0 { body["run_sec"] = runSec }
        return try Status.decode(try await call("POST", "climate", body))
    }

    func climateRule(id: String, onAboveC: Double, offAtOrBelowC: Double, minOnSec: Int, autoArmed: Bool) async throws -> Status {
        let body: [String: Any] = [
            "id": id,
            "on_above_c": onAboveC,
            "off_at_or_below_c": offAtOrBelowC,
            "min_on_sec": minOnSec,
            "auto_armed": autoArmed,
        ]
        return try Status.decode(try await call("POST", "climate/rule", body))
    }

    func unpair() async { _ = try? await call("POST", "unpair", [:]) }

    /// The certificate a controller presents, for manual pairing. Sends no request body.
    static func presentedPin(_ base: String) async -> String? {
        guard let url = URL(string: base + "/readyz") else { return nil }
        let d = PinDelegate(pin: nil, capture: true)
        let c = URLSessionConfiguration.ephemeral
        c.timeoutIntervalForRequest = 8
        let s = URLSession(configuration: c, delegate: d, delegateQueue: nil)
        defer { s.finishTasksAndInvalidate() }
        _ = try? await s.data(from: url)
        return d.presented
    }

    /// Whether the system trust store accepts the controller (a real certificate).
    static func systemTrusted(_ base: String) async -> Bool {
        guard let url = URL(string: base + "/readyz") else { return false }
        let c = URLSessionConfiguration.ephemeral
        c.timeoutIntervalForRequest = 8
        let s = URLSession(configuration: c)
        defer { s.finishTasksAndInvalidate() }
        return (try? await s.data(from: url)) != nil
    }
}
