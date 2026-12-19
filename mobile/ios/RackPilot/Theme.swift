import SwiftUI

extension Color {
    init(hex: UInt32) {
        self.init(red: Double((hex >> 16) & 0xFF) / 255, green: Double((hex >> 8) & 0xFF) / 255, blue: Double(hex & 0xFF) / 255)
    }
    static let moon = Color(hex: 0xFFD27A)
    static let good = Color(hex: 0x34C77B)
    static let warn = Color(hex: 0xFFA43A)
    static let bad = Color(hex: 0xFF5A5F)
}

enum Sky {
    static func gradient(_ c: [UInt32]) -> LinearGradient {
        LinearGradient(colors: c.map(Color.init(hex:)), startPoint: .topLeading, endPoint: .bottomTrailing)
    }
    static let night = gradient([0x2B3A8F, 0x151C4D, 0x0D1030])
    static let warning = gradient([0xFF9A3D, 0xE0562E, 0x8E2C4E])
    static let working = gradient([0x6A4BFF, 0x3A2A9C, 0x1A1450])
    static let asleep = gradient([0x111735, 0x070A1A, 0x02030A])
    static let morning = gradient([0xFFC371, 0xFF8E6E, 0x5A4FCF])
    static let trouble = gradient([0xFF5A5F, 0xB0233A, 0x4A0E25])
    static let idle = gradient([0x3A4566, 0x1E2540])
}

func stateColor(_ s: String) -> Color {
    switch s {
    case "on", "ready": return .good
    case "off": return Color(hex: 0x8A93B5)
    case "booting", "stopping": return .warn
    default: return .bad
    }
}

/// Twinkling stars for the night sky.
struct Stars: View {
    private let stars: [(CGFloat, CGFloat, CGFloat)] = (0..<26).map { _ in (.random(in: 0...1), .random(in: 0...1), .random(in: 0...1)) }
    var body: some View {
        TimelineView(.animation(minimumInterval: 1 / 15)) { t in
            Canvas { ctx, size in
                let phase = t.date.timeIntervalSinceReferenceDate
                for (i, s) in stars.enumerated() {
                    let tw = 0.6 + 0.4 * sin(phase * 1.2 + Double(i))
                    let r = 1 + s.2 * 1.4
                    ctx.opacity = (0.15 + 0.45 * s.2) * tw
                    ctx.fill(Path(ellipseIn: CGRect(x: s.0 * size.width, y: s.1 * size.height, width: r * 2, height: r * 2)), with: .color(.white))
                }
            }
        }
        .allowsHitTesting(false)
    }
}
