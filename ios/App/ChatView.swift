import SwiftUI

struct ChatView: View {
    @Environment(LibrarySession.self) private var session
    @Environment(\.dismiss) private var dismiss
    @Environment(\.scenePhase) private var phase
    @State private var model: ChatModel
    @State private var previewSelection = WidgetPreview.Selection()
    @State private var approval: WidgetReview?
    @State private var guide = false
    @State private var discard = false
    @FocusState private var writing: Bool

    init(_ start: ChatStart, client: DeviceClient, library: LibrarySession) {
        _model = State(initialValue: ChatModel(start, client: client, library: library))
    }

    var body: some View {
        NavigationStack {
            ScrollViewReader { scroll in
                ScrollView {
                    VStack(alignment: .leading, spacing: 18) {
                        if model.update?.messages.isEmpty != false && !model.running {
                            introduction
                        }
                        if let update = model.update {
                            if update.omitted == true {
                                Text("Showing recent messages. Find the full conversation in History.").font(.footnote)
                            }
                            ConversationLines(lines: update.messages)
                            if let partial = update.partial { Text(verbatim: partial) }
                            if let notice = update.notice { Text(notice).font(.callout.weight(.medium)) }
                            if let questions = update.pending {
                                QuestionForm(model: model, request: questions).id(questions.id)
                            }
                        }
                        if let tool = model.result {
                            result(tool).id("result")
                        }
                        if let problem = model.problem {
                            Label(problem, systemImage: "exclamationmark.circle").font(.callout)
                            Button("Reconnect") { Task { await model.reconnect() } }
                        }
                        if model.uncertain { delivery }
                        Color.clear.frame(height: 1).id("bottom")
                    }
                    .frame(maxWidth: 640, alignment: .leading)
                    .padding(20)
                    .frame(maxWidth: .infinity)
                }
                .scrollDismissesKeyboard(.interactively)
                .onChange(of: model.update?.revision) { _, _ in
                    if model.update?.pending == nil && !writing {
                        if model.review == nil { scroll.scrollTo("bottom", anchor: .bottom) }
                    }
                }
                .onChange(of: model.review?.projection.freshness) { _, _ in
                    if model.review != nil { scroll.scrollTo("result", anchor: .top) }
                }
                .onChange(of: model.update?.pending?.id) { _, id in
                    if let id { scroll.scrollTo(id, anchor: .top) }
                }
            }
            .background(.paper)
            .safeAreaInset(edge: .bottom) { composer }
            .navigationTitle(model.start.title)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button(model.running ? "Hide" : "Done") {
                        model.finish()
                        dismiss()
                    }.disabled(model.busy)
                }
            }
            .sheet(item: $approval) { review in
                ReviewAccess(review: review) { outcome in
                    guide = outcome == .approved
                    Task { await model.refreshReview() }
                }
            }
        }
        .alert("Use AI for this chat?", isPresented: Binding(
            get: { model.awaitingApproval != nil },
            set: { if !$0 { model.awaitingApproval = nil } }
        ), presenting: model.awaitingApproval) { submission in
            Button("Allow and send") { Task { await model.allow(submission) } }
            Button("Cancel", role: .cancel) {}
        } message: { _ in
            Text("\(model.server) may share your messages, chat history, tool contents and saved data with its AI provider. The agent can edit this tool and its data. Charges may apply.")
        }
        .interactiveDismissDisabled(model.busy)
        .task { await model.enter() }
        .onDisappear { model.leave() }
        .onChange(of: phase) { _, phase in
            if phase == .background { model.leave() }
            if phase == .active { Task { await model.enter() } }
        }
    }

    @ViewBuilder private var introduction: some View {
        let creating = model.start.tool == nil
        Text(creating ? "What would you like to track?" : "What would you like to change?")
            .font(.system(.title2, design: .serif, weight: .bold))
            .accessibilityAddTraits(.isHeader)
        Text(creating
             ? "Describe a tool and what you want to see or do on your Home Screen."
             : "Describe the change. The agent can inspect and edit this tool, its widget and saved data.")
            .foregroundStyle(.mutedInk)

        if creating, let client = session.client {
            NavigationLink {
                TemplateList(client: client, library: session, didCreate: open)
            } label: {
                VStack(alignment: .leading, spacing: 5) {
                    Label("Choose a template", systemImage: "rectangle.grid.2x2")
                        .font(.headline)
                    Text("Create without using the agent.").font(.callout).foregroundStyle(.mutedInk)
                }
                Spacer()
                Image(systemName: "chevron.right").font(.footnote)
            }
            .padding(16).background(.panel, in: RoundedRectangle(cornerRadius: 16))
            .accessibilityIdentifier("templates")
        }
        if let reason = model.availability?.detail {
            Text(reason).font(.callout)
            if let url = session.account?.origin.url.appending(component: "settings") {
                Link("Open web Settings", destination: url)
            }
            Button("Check again") { Task { await model.reconnect() } }
        } else if model.availability == .ready {
            Text("Try asking").font(.subheadline.weight(.medium)).foregroundStyle(.mutedInk)
            let sample = creating
                ? String(localized: "Make me a water tracker with a goal of eight glasses and a one-tap button.")
                : String(localized: "Build a Home Screen widget for this tool using my saved data.")
            suggestion(sample)
            if creating {
                suggestion(String(localized: "Create a fictional savings goal with two fixed deposit buttons and a seven-day trend."))
            }
        }
    }

    private func suggestion(_ title: String) -> some View {
        Button {
            model.message = title
            writing = false
        } label: {
            HStack(alignment: .top) {
                Text(verbatim: title).multilineTextAlignment(.leading)
                Spacer(minLength: 6)
                Image(systemName: "arrow.down.left").accessibilityHidden(true)
            }
            .font(.callout).padding(14)
            .background(.panel, in: RoundedRectangle(cornerRadius: 14))
        }
    }

    private var delivery: some View {
        VStack(alignment: .leading, spacing: 10) {
            Text("Delivery unconfirmed").font(.headline)
            Text("Check this chat and your tool before sending another message. We haven’t retried the request.")
            Button("Check delivery") { Task { await model.reconnect() } }
            Button("I’ve checked the conversation") { discard = true }
        }.font(.callout)
        .confirmationDialog("Allow a new message?", isPresented: $discard) {
            Button("Keep draft and allow sending") { model.discardUnconfirmed() }
        } message: {
            Text("If the first request reached the agent, resending it could make the change twice and use more allowance.")
        }
    }

    @ViewBuilder private var composer: some View {
        @Bindable var model = model
        let pending = model.update?.pending
        VStack(alignment: .leading, spacing: 8) {
            if model.running || model.busy {
                HStack {
                    if pending == nil { ProgressView() }
                    Text(pending == nil ? "Working" : "Waiting for your answer").font(.subheadline)
                    Spacer()
                    Button("Stop", role: .destructive) { Task { await model.stop() } }.disabled(model.busy)
                }
            }
            if model.availability == .ready || pending != nil {
                HStack(alignment: .bottom, spacing: 12) {
                    TextField(pending == nil ? "Message the agent" : "Reply instead", text: $model.message, axis: .vertical)
                        .lineLimit(1...6)
                        .focused($writing)
                        .accessibilityIdentifier("chat-draft")
                        .padding(12)
                        .background {
                            RoundedRectangle(cornerRadius: 16)
                                .fill(.panel)
                                .onTapGesture { writing = true }
                        }
                    Button {
                        writing = false
                        Task {
                            if let pending { await model.answer(pending, redirect: model.message) }
                            else { await model.send() }
                        }
                    } label: {
                        Image(systemName: "arrow.up.circle.fill").font(.system(size: 36))
                            .frame(width: 44, height: 44)
                    }
                    .accessibilityLabel("Send")
                    .accessibilityIdentifier("send-prompt")
                    .keyboardShortcut(.return, modifiers: .command)
                    .disabled(pending == nil ? !model.canSend : model.message.isEmpty || model.busy)
                }
                if model.message.utf8.count > 16_384 {
                    Text("Shorten the message to 16 KB.").font(.caption)
                } else if model.update?.messages.isEmpty != false {
                    Text("Sending uses your server’s agent and may incur charges.")
                        .font(.caption).foregroundStyle(.secondary)
                }
            } else if model.reconnecting { ProgressView("Checking agent") }
        }
        .frame(maxWidth: 640).padding(.horizontal, 18).padding(.vertical, 10)
        .frame(maxWidth: .infinity).background(.regularMaterial)
    }

    @ViewBuilder private func result(_ tool: Tool) -> some View {
        VStack(alignment: .leading, spacing: 14) {
            Label(tool.title, systemImage: "checkmark.circle").font(.headline)
            if let review = model.review {
                Text("Live preview · Taps here won’t save changes.").font(.footnote).foregroundStyle(.mutedInk)
                WidgetPreview(value: review.projection, selection: $previewSelection) { tap in
                    guard let client = session.client else { throw MobileError.expired }
                    return try await client.review(tool, simulation: tap).projection
                }
                if session.home?.binding(for: tool.id)?.active == true {
                    Label("Allowed on this device", systemImage: "checkmark.shield")
                    DisclosureGroup("Add to Home Screen", isExpanded: $guide) { InstallationGuide() }
                } else if review.review.reviewToken != nil {
                    Button("Review access") { approval = review }
                        .buttonStyle(.borderedProminent).accessibilityIdentifier("chat-review")
                } else {
                    Text("Open the tool to check compatibility and repair the widget before allowing access.")
                        .font(.callout)
                }
            }
            Button("Open tool") { open(tool) }.disabled(model.busy || model.running)
        }
        .padding(16).background(.panel, in: RoundedRectangle(cornerRadius: 20))
    }

    private func open(_ tool: Tool) {
        model.finish()
        session.path = [tool]
        dismiss()
    }
}

struct ConversationLines: View {
    let lines: [ChatLine]

    var body: some View {
        ForEach(lines.indices, id: \.self) { index in
            let message = lines[index]
            switch message.role {
            case "user":
                Text(verbatim: message.text)
                    .textSelection(.enabled)
                    .padding(14).background(.panel, in: RoundedRectangle(cornerRadius: 16))
                    .frame(maxWidth: .infinity, alignment: .trailing)
            case "assistant":
                Text(verbatim: message.text).textSelection(.enabled)
            case "tool":
                Label(message.text, systemImage: message.failed == true ? "exclamationmark.triangle" : "wrench")
                    .font(.footnote).foregroundStyle(.mutedInk)
            case "questions":
                if let group = message.questions {
                    ForEach(group.questions) { item in Text(verbatim: item.question).font(.headline) }
                    ForEach(group.answers ?? [], id: \.id) { item in Text(verbatim: item.description) }
                    if let reply = group.message { Text(verbatim: reply) }
                    if group.cancelled == true { Text("Skipped").font(.callout) }
                }
            default: EmptyView()
            }
        }
    }
}
