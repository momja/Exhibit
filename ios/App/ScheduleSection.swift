import SwiftUI

struct ToolSchedule: Decodable, Identifiable, Sendable {
    let id: String
    let key: String
    let interval: Int
    let lastAttempt: Int64
    let lastSuccess: Int64?
    let failed: Bool
    let enabled: Bool
}

@Observable @MainActor
final class ScheduleModel {
    private(set) var schedules: [ToolSchedule]?
    private(set) var problem: String?
    private(set) var working = false

    func update(_ tool: Tool, using client: DeviceClient, library: LibrarySession, stopping: ToolSchedule? = nil) async {
        guard !working else { return }
        working = true
        defer { working = false }
        problem = nil
        do {
            let path = "/library/" + tool.id + "/schedules"
            if let stopping {
                guard Origin.isIdentifier(stopping.id) else { throw MobileError.incompatible }
                let _: EmptyResponse = try await client.request(path + "/" + stopping.id, method: "DELETE")
                // Stopping changes freshness even when the saved value is identical.
                await library.didEdit(tool.id, using: client)
            }
            struct Jobs: Decodable { let schedules: [ToolSchedule] }
            let result: Jobs = try await client.request(path)
            schedules = result.schedules
        } catch {
            schedules = nil
            if error as? MobileError == .expired && library.client?.enrollment == client.enrollment { library.handle(error) }
            if error as? MobileError != .missing && !(error is CancellationError) { problem = error.localizedDescription }
        }
    }
}

struct ScheduleSection: View {
    @Environment(LibrarySession.self) private var library
    let tool: Tool
    let client: DeviceClient
    let model: ScheduleModel
    @State private var stopping: ToolSchedule?

    var body: some View {
        Section {
            if let problem = model.problem {
                Text(verbatim: problem).font(.callout)
                Button("Check schedules again") { Task { await model.update(tool, using: client, library: library) } }
            }
            if let jobs = model.schedules, !jobs.isEmpty {
                ForEach(jobs) { job in
                    VStack(alignment: .leading, spacing: 5) {
                        Text(verbatim: job.key).font(.headline)
                        if job.enabled {
                            Text("Every \(job.interval / 3600) h").font(.caption)
                        } else { Text("Paused by server").font(.caption) }
                        if job.failed && job.lastAttempt > 0 {
                            let time = Date(epoch: job.lastAttempt).formatted(date: .abbreviated, time: .shortened)
                            Label("Refresh failed · \(time)", systemImage: "exclamationmark.triangle")
                                .font(.callout)
                        }
                        let saved = job.lastSuccess ?? (job.failed ? 0 : job.lastAttempt)
                        if saved > 0 {
                            let time = Date(epoch: saved).formatted(date: .abbreviated, time: .shortened)
                            Text("Last saved · \(time)").font(.callout)
                            let age = Text(Date(epoch: saved), style: .relative)
                            Text("Refreshed \(age) ago").font(.caption)
                        } else { Text("No confirmed refresh yet").font(.callout) }
                        Button("Stop schedule", role: .destructive) { stopping = job }
                            .buttonStyle(.bordered).disabled(model.working)
                    }
                }
                if let origin = library.account?.origin {
                    let url = origin.url.appending(path: "connections").appending(queryItems: [
                        URLQueryItem(name: "advanced", value: "1"), URLQueryItem(name: "artifact", value: tool.id)
                    ])
                    Link("Manage sources on the web", destination: url)
                }
            }
        } header: {
            if model.problem != nil || model.schedules?.isEmpty == false { Text("Your scheduled sources") }
        } footer: {
            if model.schedules?.isEmpty == false {
                Text("The server updates this tool’s saved data. Removing a widget or disconnecting this device leaves these schedules running.")
            }
        }
        .confirmationDialog("Stop future refreshes?", isPresented: Binding(
            get: { stopping != nil }, set: { if !$0 { stopping = nil } }
        ), presenting: stopping) { job in
            Button("Stop schedule", role: .destructive) {
                Task { await model.update(tool, using: client, library: library, stopping: job) }
            }
        } message: { _ in Text("Saved values remain. This stops this source for your account.") }
    }
}
