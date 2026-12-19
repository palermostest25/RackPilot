import SwiftUI

struct PairView: View {
    @EnvironmentObject private var model: AppModel
    @State private var scanning = false
    @State private var manual = false
    @State private var url = "https://"
    @State private var code = ""
    @State private var scanError: String?

    var body: some View {
        ZStack {
            Sky.night.ignoresSafeArea()
            Stars().ignoresSafeArea()
            ScrollView {
                VStack(spacing: 20) {
                    Image(systemName: "moon.fill")
                        .font(.system(size: 48))
                        .foregroundStyle(Color.moon)
                        .frame(width: 96, height: 96)
                        .background(.white.opacity(0.1), in: Circle())
                        .padding(.top, 48)
                    Text("RackPilot").font(.system(size: 40, weight: .semibold, design: .rounded))
                    Text("Put the rack to bed early, push tonight's shutdown back, or skip it, and get an alert before it happens.")
                        .multilineTextAlignment(.center)
                        .foregroundStyle(.white.opacity(0.75))
                    VStack(alignment: .leading, spacing: 12) {
                        Text("Pair this phone").font(.headline)
                        step(1, "Open RackPilot on your computer.")
                        step(2, "In the Simple view, find Phone app and choose Pair a phone.")
                        step(3, "Scan the QR code it shows.")
                    }
                    .padding(20)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(.white.opacity(0.08), in: RoundedRectangle(cornerRadius: 24, style: .continuous))
                    Button {
                        scanError = nil
                        scanning = true
                    } label: {
                        Label(model.busy == "pair" ? "Pairing…" : "Scan QR code", systemImage: "qrcode.viewfinder")
                            .font(.headline).frame(maxWidth: .infinity, minHeight: 56)
                    }
                    .buttonStyle(.borderedProminent)
                    .buttonBorderShape(.roundedRectangle(radius: 18))
                    .tint(Color(hex: 0x8E9BFF))
                    .disabled(model.busy == "pair")
                    Button(manual ? "Hide manual entry" : "Enter the code instead") { withAnimation(.snappy) { manual.toggle() } }
                        .foregroundStyle(.white)
                    if manual {
                        VStack(spacing: 12) {
                            TextField("https://rackpilot.local:8787", text: $url)
                                .keyboardType(.URL).textInputAutocapitalization(.never).autocorrectionDisabled()
                            TextField("ABCD-EFGH", text: $code)
                                .textInputAutocapitalization(.characters).autocorrectionDisabled()
                                .onChange(of: code) { _, v in code = String(v.uppercased().prefix(9)) }
                            Button {
                                var u = url.trimmingCharacters(in: .whitespaces)
                                while u.hasSuffix("/") { u.removeLast() }
                                scanError = nil
                                model.pair(PairLink(url: u, code: code, pin: nil))
                            } label: {
                                Text("Pair").font(.headline).frame(maxWidth: .infinity, minHeight: 50)
                            }
                            .buttonStyle(.borderedProminent)
                            .disabled(code.replacingOccurrences(of: "-", with: "").count != 8 || model.busy != nil || !PairLink.validAddress(url.trimmingCharacters(in: .whitespaces)))
                        }
                        .textFieldStyle(.roundedBorder)
                        .transition(.opacity.combined(with: .move(edge: .top)))
                    }
                    if let e = scanError ?? model.error {
                        Text(e).foregroundStyle(Color(hex: 0xFFB4B4)).multilineTextAlignment(.center)
                    }
                }
                .foregroundStyle(.white)
                .padding(24)
            }
        }
        .preferredColorScheme(.dark)
        .sheet(isPresented: $scanning) {
            ZStack(alignment: .bottom) {
                ScannerView { text in
                    scanning = false
                    if let link = PairLink.parse(text) { model.pair(link) } else { scanError = "That isn't a RackPilot pairing code." }
                }
                .ignoresSafeArea()
                Text("Point the camera at the QR code in RackPilot")
                    .font(.subheadline.weight(.semibold))
                    .padding(.horizontal, 16).padding(.vertical, 10)
                    .background(.ultraThinMaterial, in: Capsule())
                    .padding(.bottom, 40)
            }
        }
        .alert("Trust this controller?", isPresented: Binding(get: { model.trust != nil }, set: { if !$0 { model.trust = nil } }), presenting: model.trust) { t in
            Button("Trust and pair") { model.pair(t.link, approvedPin: t.fingerprint) }
            Button("Cancel", role: .cancel) { model.trust = nil }
        } message: { t in
            Text("It uses its own certificate. Check that this matches the fingerprint under the pairing code in RackPilot:\n\n" + stride(from: 0, to: 16, by: 4).map { i in
                let s = t.fingerprint.index(t.fingerprint.startIndex, offsetBy: i)
                return String(t.fingerprint[s..<t.fingerprint.index(s, offsetBy: 4)])
            }.joined(separator: " "))
        }
    }

    private func step(_ n: Int, _ text: String) -> some View {
        HStack(alignment: .top, spacing: 12) {
            Text("\(n)").font(.caption.weight(.bold)).frame(width: 24, height: 24).background(.white.opacity(0.16), in: Circle())
            Text(text).foregroundStyle(.white.opacity(0.85))
        }
    }
}
