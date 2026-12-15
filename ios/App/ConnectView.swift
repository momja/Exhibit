import SwiftUI

struct ConnectView: View {
    @Environment(LibrarySession.self) private var session
    @FocusState private var enteringAddress: Bool
    @Environment(\.dynamicTypeSize) private var typeSize

    var body: some View {
        @Bindable var session = session
        GeometryReader { geometry in
            ScrollView {
                VStack(alignment: .leading, spacing: 24) {
                    VStack(alignment: .leading, spacing: 12) {
                        Image(.exhibitLogo)
                            .resizable().scaledToFit().frame(width: 64, height: 64)
                            .accessibilityHidden(true)
                        Text("Exhibit")
                            .font(.system(.largeTitle, design: .serif, weight: .bold))
                            .accessibilityAddTraits(.isHeader)
                        Text("Bring your tools to your Home Screen. Connect to the server where you use Exhibit.")
                            .foregroundStyle(.mutedInk)
                    }
                    VStack(alignment: .leading, spacing: 8) {
                        Text("Server address").font(.headline)
                        TextField("Server address", text: $session.address,
                                  prompt: Text(verbatim: typeSize.isAccessibilitySize ? "https://" : "https://example.org").foregroundStyle(.mutedInk))
                            .accessibilityLabel("Server address")
                            .accessibilityIdentifier("server")
                            .disabled(session.busy)
                            .onChange(of: session.address) { _, _ in
                                session.needsCode = false
                                session.pairingCode = ""
                                session.message = nil
                            }
                            .keyboardType(.URL)
                            .textContentType(.URL)
                            .textInputAutocapitalization(.never)
                            .autocorrectionDisabled()
                            .submitLabel(.go)
                            .focused($enteringAddress)
                            .onSubmit(connect)
                            .padding(14)
                            .background(.panel, in: RoundedRectangle(cornerRadius: 12))
                            .overlay {
                                RoundedRectangle(cornerRadius: 12)
                                    .stroke(enteringAddress ? .ink : .mutedInk, lineWidth: enteringAddress ? 2 : 1)
                            }
                        if session.needsCode {
                            Text("Enter the one-time pairing code from your server operator.")
                            SecureField("Pairing code", text: $session.pairingCode)
                                .textContentType(.oneTimeCode).textFieldStyle(.roundedBorder)
                                .submitLabel(.go).onSubmit(connect)
                        }
                        if !session.needsCode {
                            Toggle(isOn: $session.privateSignIn) {
                                Text("Use another account").font(.callout)
                                    .fixedSize(horizontal: false, vertical: true)
                            }
                            .disabled(session.busy)
                            .accessibilityHint("Asks the browser for a private sign-in.")
                        }
                        if let message = session.message {
                            Label(message, systemImage: "exclamationmark.circle")
                                .font(.callout).fixedSize(horizontal: false, vertical: true)
                                .accessibilityIdentifier("connection-error")
                        }
                    }
                    Button(action: connect) {
                        if session.busy {
                            ProgressView().tint(.panel).frame(maxWidth: .infinity)
                                .accessibilityLabel("Connecting")
                        } else {
                            Text("Connect to Exhibit").font(.headline)
                                .multilineTextAlignment(.center)
                                .fixedSize(horizontal: false, vertical: true)
                                .frame(maxWidth: .infinity)
                        }
                    }
                    .controlSize(.large)
                    .buttonStyle(.borderedProminent)
                    .foregroundStyle(.panel)
                    .accessibilityIdentifier("connect")
                    .disabled(session.busy)
                    Text("You’ll sign in on your server. Choose which widgets to allow on this device after you connect.")
                        .foregroundStyle(.mutedInk).font(.footnote)
                }
                .foregroundStyle(.ink)
                // Let long translations and larger type grow into the scroll view.
                .fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: 440)
                .padding(28)
                .frame(maxWidth: .infinity, minHeight: geometry.size.height)
            }
            .scrollDismissesKeyboard(.interactively)
            .background(.paper)
        }
    }

    private func connect() {
        enteringAddress = false
        Task { await session.connect() }
    }
}
