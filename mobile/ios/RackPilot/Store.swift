import Foundation
import Security

struct Pairing: Codable, Equatable {
    var url: String
    var token: String
    var pin: String?
    var api: API { API(base: url, token: token, pin: pin) }
}

/// The pairing lives in the Keychain (this device only); preferences in UserDefaults.
enum Store {
    private static let service = "io.github.palermostest25.rackpilot"
    private static let defaults = UserDefaults.standard

    static var pairing: Pairing? {
        get {
            let q: [String: Any] = [kSecClass as String: kSecClassGenericPassword, kSecAttrService as String: service,
                                    kSecAttrAccount as String: "pairing", kSecReturnData as String: true]
            var out: AnyObject?
            guard SecItemCopyMatching(q as CFDictionary, &out) == errSecSuccess, let data = out as? Data else { return nil }
            return try? JSONDecoder().decode(Pairing.self, from: data)
        }
        set {
            let q: [String: Any] = [kSecClass as String: kSecClassGenericPassword, kSecAttrService as String: service, kSecAttrAccount as String: "pairing"]
            for key in ["status", "alerted", "scheduledTag", "scheduledFire", "result", "blocked"] {
                defaults.removeObject(forKey: key)
            }
            SecItemDelete(q as CFDictionary)
            guard let newValue, let data = try? JSONEncoder().encode(newValue) else {
                defaults.removeObject(forKey: "status")
                return
            }
            var add = q
            add[kSecValueData as String] = data
            add[kSecAttrAccessible as String] = kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly
            SecItemAdd(add as CFDictionary, nil)
        }
    }

    /// Minutes before a shutdown to alert. 0 turns alerts off.
    static var leadMinutes: Int {
        get { defaults.object(forKey: "lead") as? Int ?? 10 }
        set { defaults.set(newValue, forKey: "lead") }
    }

    static var lastStatus: Status? {
        get { defaults.data(forKey: "status").flatMap { try? Status.decode($0) } }
        set { defaults.set(newValue?.encoded(), forKey: "status") }
    }

    static var lastResult: String {
        get { defaults.string(forKey: "result") ?? "" }
        set { defaults.set(newValue, forKey: "result") }
    }
}
