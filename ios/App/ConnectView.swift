import SwiftUI

struct ConnectView: View {
    @Environment(LibrarySession.self) private var session
    private enum Field { case server, code }
    @FocusState private var input: Field?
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
                        Text("Bring your tools to your Home Screen.")
                            .foregroundStyle(.mutedInk)
                    }
                    VStack(alignment: .leading, spacing: 8) {
                        if session.usingDefaultWebsite {
                            HStack(alignment: .firstTextBaseline) {
                                Image(systemName: "globe")
                                    .accessibilityHidden(true)
                                Text(verbatim: session.address)
                                    .fixedSize(horizontal: false, vertical: true)
                                    .frame(maxWidth: .infinity, alignment: .leading)
                                    .accessibilityLabel("Website")
                                    .accessibilityValue(Text(verbatim: session.address))
                                    .accessibilityIdentifier("website")
                            }
                            .font(.callout.weight(.medium))
                        } else {
                            serverField
                        }
                        if session.needsCode {
                            Text("Enter the 16-character pairing code from your server operator.")
                                .font(.callout).padding(.top, 8)
                            SecureField("Pairing code", text: $session.pairingCode,
                                        prompt: Text("Pairing code").foregroundStyle(.mutedInk))
                                .accessibilityIdentifier("pairing-code")
                                .disabled(session.busy)
                                .textContentType(.oneTimeCode)
                                .textInputAutocapitalization(.characters)
                                .autocorrectionDisabled()
                                .focused($input, equals: .code)
                                .submitLabel(.go).onSubmit(connect)
                                .onChange(of: session.pairingCode) { _, code in
                                    if !code.isEmpty { session.message = nil }
                                }
                                .padding(14)
                                .connectionField(focused: input == .code)
                        } else if !session.usingDefaultWebsite {
                            Toggle(isOn: $session.privateSignIn) {
                                Text("Use another account").font(.callout)
                                    .fixedSize(horizontal: false, vertical: true)
                            }
                            .disabled(session.busy)
                            .accessibilityIdentifier("private-sign-in")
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
                    .disabled(session.busy || missingCode)
                    if session.defaultWebsite != nil {
                        websiteOptions
                    }
                    if session.needsCode {
                        Text("This code connects you as the server owner. You choose which widgets to allow on this device.")
                            .foregroundStyle(.mutedInk).font(.footnote)
                    } else if !session.usingDefaultWebsite {
                        Text("You’ll sign in on your server. Choose which widgets to allow on this device after you connect.")
                            .foregroundStyle(.mutedInk).font(.footnote)
                    }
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

    @ViewBuilder private var serverField: some View {
        let address = Binding(get: { session.address }, set: changeAddress)
        Text("Server address").font(.headline)
        HStack(spacing: 0) {
            TextField("Server address", text: address,
                      prompt: Text(verbatim: typeSize.isAccessibilitySize ? "https://" : "https://example.org")
                        .foregroundStyle(.mutedInk), axis: .vertical)
                .lineLimit(1...4)
                .fixedSize(horizontal: false, vertical: true)
                // iPadOS 26 can retain the old line count after a text-size
                // change. Remeasure the field while keeping the bound URL.
                .id(typeSize)
                .accessibilityLabel("Server address")
                .accessibilityIdentifier("server")
                .keyboardType(.URL)
                .textContentType(.URL)
                .textInputAutocapitalization(.never)
                .autocorrectionDisabled()
                .submitLabel(.go)
                .focused($input, equals: .server)
                .onSubmit(connect)
                .padding(.vertical, 14)
                .padding(.leading, 14)
            if !session.address.isEmpty {
                Button {
                    session.updateServerAddress("")
                    input = .server
                } label: {
                    Image(systemName: "xmark.circle.fill")
                        .foregroundStyle(.mutedInk)
                        .frame(minWidth: 44, minHeight: 44)
                        .contentShape(Rectangle())
                }
                .accessibilityLabel("Clear server address")
                .accessibilityIdentifier("clear-server")
            }
        }
        .disabled(session.busy)
        .connectionField(focused: input == .server)
    }

    private func changeAddress(_ value: String) {
        // Read the edit here before onChange can group it with other keys.
        if Self.isReturnEdit(from: session.address, to: value) {
            if input == .server { connect() }
        } else {
            session.updateServerAddress(value)
        }
    }

    // A wrapping field inserts a newline at the cursor for Go. Require a
    // single insertion so pasting a multiline address won't submit it.
    static func isReturnEdit(from original: String, to edited: String) -> Bool {
        guard let newline = edited.firstIndex(of: "\n") else { return false }
        var text = edited
        text.remove(at: newline)
        return text == original
    }

    private var websiteOptions: some View {
        Button {
            input = nil
            if session.usingDefaultWebsite {
                session.editServer()
            } else {
                session.useDefaultWebsite()
            }
        } label: {
            Group {
                if session.usingDefaultWebsite {
                    Label("Advanced", systemImage: "slider.horizontal.3")
                } else {
                    Label("Use default website", systemImage: "arrow.uturn.backward")
                }
            }
            .font(.callout.weight(.medium))
            .foregroundStyle(.ink)
            .fixedSize(horizontal: false, vertical: true)
            .frame(maxWidth: .infinity, minHeight: 44)
            .contentShape(Rectangle())
        }
        .accessibilityIdentifier(session.usingDefaultWebsite ? "advanced" : "use-default")
        .disabled(session.busy)
    }

    private var missingCode: Bool {
        session.needsCode && session.pairingCode.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    private func connect() {
        guard !missingCode else { input = .code; return }
        input = nil
        Task { await session.connect() }
    }
}

private extension View {
    func connectionField(focused: Bool) -> some View {
        background(.panel, in: RoundedRectangle(cornerRadius: 12))
            .overlay {
                RoundedRectangle(cornerRadius: 12)
                    .stroke(focused ? .ink : .mutedInk, lineWidth: focused ? 2 : 1)
            }
    }
}
