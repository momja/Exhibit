import CryptoKit
import Foundation

/// Drafts belong only to the foreground app. The extension cannot read this
/// container. An old editor task cannot recreate drafts after an account reset.
struct AuthorDrafts: Sendable {
    private let client: DeviceClient
    private let root: URL
    private let file: URL

    static var root: URL {
        #if DEBUG
        // Hosted tests can expire a synthetic session in an installed app.
        // Keep both writes and sign-out cleanup away from its saved drafts.
        if ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] != nil {
            return URL.temporaryDirectory.appending(path: "Test author drafts", directoryHint: .isDirectory)
        }
        #endif
        return URL.applicationSupportDirectory.appending(path: "Author drafts", directoryHint: .isDirectory)
    }

    init(_ client: DeviceClient, key: String, root: URL = Self.root) {
        self.client = client
        self.root = root
        let digest = SHA256.hash(data: Data(key.utf8))
        let name = digest.map { String(format: "%02x", $0) }.joined()
        file = root.appending(component: client.enrollment.generation.uuidString, directoryHint: .isDirectory)
            .appending(component: name)
    }

    func load<T: Decodable>(_ type: T.Type) throws -> T? {
        try client.vault.read(client.enrollment) { _ in
            guard FileManager.default.fileExists(atPath: file.path) else { return nil }
            return try JSONDecoder().decode(type, from: Data(contentsOf: file))
        }
    }

    func save<T: Encodable>(_ value: T) throws {
        let data = try JSONEncoder().encode(value)
        try client.vault.read(client.enrollment) { _ in
            let folder = file.deletingLastPathComponent()
            try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true,
                attributes: [.protectionKey: FileProtectionType.complete])
            var container = root
            var values = URLResourceValues()
            values.isExcludedFromBackup = true
            try container.setResourceValues(values)
            try data.write(to: file, options: [.atomic, .completeFileProtection])
        }
    }

    func remove() {
        try? FileManager.default.removeItem(at: file)
    }

    static func purge(except current: Enrollment? = nil, root: URL = Self.root) {
        let files = FileManager.default
        guard let existing = try? files.contentsOfDirectory(at: root, includingPropertiesForKeys: nil) else { return }
        for folder in existing where folder.lastPathComponent != current?.generation.uuidString {
            try? files.removeItem(at: folder)
        }
    }
}
