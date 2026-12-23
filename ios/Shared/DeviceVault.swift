import CryptoKit
import Foundation
import Security

enum Audience: String, Codable, Sendable {
    #if !WIDGET_EXTENSION
    case app
    #endif
    case widget
}

struct Enrollment: Codable, Equatable, Sendable {
    let generation: UUID
    let address: String
    let device: String
    // Remember how the account was added even if a new build changes its
    // website. Older enrollments have no preference recorded.
    let selfHosted: Bool?

    init(generation: UUID, address: String, device: String, selfHosted: Bool? = nil) {
        self.generation = generation
        self.address = address
        self.device = device
        self.selfHosted = selfHosted
    }

    func customServer(defaultWebsite: Origin?) -> String? {
        let showAddress = selfHosted ?? (address != defaultWebsite?.address)
        return showAddress ? address : nil
    }

    // WidgetKit persists its selection beyond sign-out. Scope configuration,
    // intents and deep links to this installation even when two servers use
    // the same binding UUID. A new enrollment always gets a fresh generation.
    func placementID(for binding: String) -> String {
        let input = generation.uuidString + "/" + address + "/" + binding
        let digest = SHA256.hash(data: Data(input.utf8))
        return UUID(uuid: digest.withUnsafeBytes { $0.loadUnaligned(as: uuid_t.self) }).uuidString.lowercased()
    }

    var api: MobileAPI {
        get throws {
            guard let origin = Origin(address), origin.address == address else { throw MobileError.incompatible }
            return MobileAPI(origin: origin)
        }
    }
}

/// The current enrollment owns the entire shared document. Replacing an
/// enrollment replaces every cache namespace, including names and pending work.
struct SharedDocument: Codable, Sendable {
    var schema = 2
    let enrollment: Enrollment
    var catalog = WidgetCatalog()

    init(enrollment: Enrollment) { self.enrollment = enrollment }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        let version = try c.decode(Int.self, forKey: .schema)
        guard version == 1 || version == 2 else { throw MobileError.incompatible }
        enrollment = try c.decode(Enrollment.self, forKey: .enrollment)
        if version == 1 {
            // The empty catalog needs the same version on both sides of a
            // fetch until the first atomic write stores it with the account.
            catalog = WidgetCatalog(version: enrollment.generation)
        } else {
            catalog = try c.decode(WidgetCatalog.self, forKey: .catalog)
        }
    }
}

private enum Keychain {
    private static func query(_ audience: Audience) throws -> [String: Any] {
        var item: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: "com.momja.Jigsmith.mobile",
            kSecAttrAccount as String: audience.rawValue,
            kSecAttrSynchronizable as String: false
        ]
        if audience == .widget {
            guard let group = Bundle.main.object(forInfoDictionaryKey: "JigsmithWidgetKeychain") as? String,
                  !group.isEmpty else { throw MobileError.locked }
            item[kSecAttrAccessGroup as String] = group
        }
        return item
    }

    static func read(_ audience: Audience) throws -> MobileToken {
        var item = try query(audience)
        item[kSecReturnData as String] = true
        var result: CFTypeRef?
        let status = SecItemCopyMatching(item as CFDictionary, &result)
        if status == errSecItemNotFound { throw MobileError.expired }
        guard status == errSecSuccess, let data = result as? Data else { throw MobileError.locked }
        return try JSONDecoder().decode(MobileToken.self, from: data)
    }

    static func write(_ token: MobileToken, _ audience: Audience) throws {
        let item = try query(audience)
        let attributes: [String: Any] = [
            kSecValueData as String: try JSONEncoder().encode(token),
            kSecAttrAccessible as String: audience == .widget
                ? kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly : kSecAttrAccessibleWhenUnlockedThisDeviceOnly
        ]
        var status = SecItemUpdate(item as CFDictionary, attributes as CFDictionary)
        if status == errSecItemNotFound {
            status = SecItemAdd(item.merging(attributes) { _, new in new } as CFDictionary, nil)
        }
        guard status == errSecSuccess else { throw MobileError.locked }
    }

    static func remove(_ audience: Audience) throws {
        let status = SecItemDelete(try query(audience) as CFDictionary)
        guard status == errSecSuccess || status == errSecItemNotFound else { throw MobileError.locked }
    }
}

/// An advisory lock is released by the kernel even if iOS terminates a process.
/// The document lock never spans an await. Rotation has its own lock per audience.
private final class ProcessLock {
    private let fd: Int32

    init(_ url: URL) throws {
        fd = open(url.path, O_CREAT | O_RDWR | O_CLOEXEC, 0o600)
        guard fd >= 0 else { throw MobileError.locked }
    }

    func acquire() throws {
        guard flock(fd, LOCK_EX) == 0 else { throw MobileError.locked }
    }

    func acquireAsync() async throws {
        for _ in 0..<100 {
            if flock(fd, LOCK_EX | LOCK_NB) == 0 { return }
            try await Task.sleep(for: .milliseconds(50))
        }
        throw MobileError.unavailable
    }

    func release() { _ = flock(fd, LOCK_UN) }
    deinit { close(fd) }
}

struct DeviceVault: Sendable {
    private let directory: URL
    private var file: URL { directory.appending(path: "account.json") }

    init() throws {
        guard let group = Bundle.main.object(forInfoDictionaryKey: "JigsmithAppGroup") as? String,
              let container = FileManager.default.containerURL(forSecurityApplicationGroupIdentifier: group)
        else { throw MobileError.locked }
        try self.init(directory: container.appending(path: "Jigsmith", directoryHint: .isDirectory))
    }

    init(directory: URL) throws {
        var folder = directory
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true,
            attributes: [.protectionKey: FileProtectionType.completeUntilFirstUserAuthentication])
        var values = URLResourceValues()
        values.isExcludedFromBackup = true
        try folder.setResourceValues(values)
        self.directory = folder
    }

    private func locked<T>(_ operation: () throws -> T) throws -> T {
        let lock = try ProcessLock(directory.appending(path: "transaction.lock"))
        try lock.acquire()
        defer { lock.release() }
        return try operation()
    }

    private func load() throws -> SharedDocument? {
        do {
            let data = try Data(contentsOf: file)
            return try JSONDecoder().decode(SharedDocument.self, from: data)
        } catch CocoaError.fileReadNoSuchFile { return nil }
        catch is DecodingError { throw MobileError.incompatible }
    }

    private func save(_ document: SharedDocument) throws {
        try JSONEncoder().encode(document).write(to: file, options: [.atomic, .completeFileProtectionUntilFirstUserAuthentication])
    }

    func current() throws -> Enrollment? { try locked { try load()?.enrollment } }

    func read<T>(_ enrollment: Enrollment, _ body: (SharedDocument) throws -> T) throws -> T {
        try locked {
            guard let current = try load(), current.enrollment == enrollment else { throw MobileError.expired }
            return try body(current)
        }
    }

    func update<T>(_ enrollment: Enrollment, _ body: (inout SharedDocument) throws -> T) throws -> T {
        try locked {
            guard var current = try load(), current.enrollment == enrollment else { throw MobileError.expired }
            let before = current.catalog.choices
            let result = try body(&current)
            try save(current)
            for old in before where current.catalog.choice(old.id)?.generation != old.generation {
                try? FileManager.default.removeItem(at: recordFile(enrollment, old))
            }
            return result
        }
    }

    private func recordDirectory(_ enrollment: Enrollment) -> URL {
        directory.appending(path: enrollment.generation.uuidString, directoryHint: .isDirectory)
    }

    private func recordFile(_ enrollment: Enrollment, _ choice: WidgetCatalog.Choice) -> URL {
        recordDirectory(enrollment).appending(component: "\(choice.id)-\(choice.generation).json")
    }

    /// Shared by both processes. A catalog change can invalidate a fetch while
    /// it is in flight. Recheck inside the same lock as the atomic replacement.
    func record(_ enrollment: Enrollment, _ choice: WidgetCatalog.Choice) throws -> WidgetRecord {
        try read(enrollment) { doc in
            try loadRecord(doc, choice)
        }
    }

    func change<T>(_ enrollment: Enrollment, _ choice: WidgetCatalog.Choice,
                   _ body: (inout WidgetRecord) throws -> T) throws -> T {
        try read(enrollment) { doc in
            var record = try loadRecord(doc, choice)
            let result = try body(&record)
            try FileManager.default.createDirectory(at: recordDirectory(enrollment), withIntermediateDirectories: true)
            try JSONEncoder().encode(record).write(to: recordFile(enrollment, choice),
                options: [.atomic, .completeFileProtectionUntilFirstUserAuthentication])
            return result
        }
    }

    private func loadRecord(_ doc: SharedDocument, _ choice: WidgetCatalog.Choice) throws -> WidgetRecord {
        guard UUID(uuidString: choice.id) != nil,
              doc.catalog.choice(choice.id)?.generation == choice.generation else { throw MobileError.missing }
        do {
            let data = try Data(contentsOf: recordFile(doc.enrollment, choice))
            let record = try JSONDecoder().decode(WidgetRecord.self, from: data)
            guard record.schema == 1 else { throw MobileError.incompatible }
            return record
        } catch CocoaError.fileReadNoSuchFile { return WidgetRecord() }
        catch is DecodingError { throw MobileError.incompatible }
    }

    // Network work may span an await. Use separate bounded, kernel-released
    // locks here so it never blocks a sign-out or a timeline's local read.
    func serialized<T: Sendable>(_ id: String, _ body: @Sendable () async throws -> T) async throws -> T {
        guard id == "catalog" || UUID(uuidString: id) != nil else { throw MobileError.incompatible }
        let lock = try ProcessLock(directory.appending(component: id + ".lock"))
        try await lock.acquireAsync()
        defer { lock.release() }
        return try await body()
    }

    private func purge(_ enrollment: Enrollment) throws {
        try FileManager.default.removeItem(at: file)
        try? FileManager.default.removeItem(at: recordDirectory(enrollment))
    }

    #if !WIDGET_EXTENSION
    // App-only controls require the foreground credential to be accessible
    // now. The action request itself still uses only the widget audience.
    func requireUnlocked(_ enrollment: Enrollment) throws {
        try read(enrollment) { _ in
            guard try Keychain.read(.app).refreshUntil > Date.now.seconds else { throw MobileError.expired }
        }
    }

    func readTokenForLogout(_ enrollment: Enrollment) throws -> MobileToken {
        try read(enrollment) { _ in try Keychain.read(.app) }
    }

    func restore() throws -> Enrollment? {
        try locked {
            guard let document = try load() else {
                // A reinstall can leave Keychain items behind without the group container.
                try Keychain.remove(.app)
                try Keychain.remove(.widget)
                return nil
            }
            do {
                _ = try Keychain.read(.app)
                _ = try Keychain.read(.widget)
            } catch MobileError.expired {
                try purge(document.enrollment)
                try Keychain.remove(.app)
                try Keychain.remove(.widget)
                throw MobileError.expired
            }
            return document.enrollment
        }
    }

    func install(origin: Origin, grant: MobileGrant, selfHosted: Bool) throws -> Enrollment {
        try locked {
            let enrollment = Enrollment(generation: UUID(), address: origin.address, device: grant.device.id,
                                        selfHosted: selfHosted)
            guard try load() == nil else { throw MobileError.conflict }
            do {
                try Keychain.write(grant.app, .app)
                try Keychain.write(grant.widget, .widget)
                try save(SharedDocument(enrollment: enrollment))
            } catch {
                try? Keychain.remove(.app)
                try? Keychain.remove(.widget)
                throw error
            }
            return enrollment
        }
    }
    #endif

    func clear(_ enrollment: Enrollment) throws {
        try locked {
            guard try load()?.enrollment == enrollment else { return }
            try purge(enrollment)
            try Keychain.remove(.widget)
            #if !WIDGET_EXTENSION
            try Keychain.remove(.app)
            #endif
        }
    }

    func widgetZone(for enrollment: Enrollment) throws -> String {
        #if DEBUG && targetEnvironment(simulator)
        if let zone = try read(enrollment, { $0.catalog.simulatorZone }) { return zone }
        #endif
        return TimeZone.autoupdatingCurrent.identifier
    }

    func pickerAllowed(_ enrollment: Enrollment) throws -> Bool {
        try read(enrollment) { _ in try Keychain.read(.widget).refreshUntil > Date.now.seconds }
    }

    func token(for enrollment: Enrollment, audience: Audience) async throws -> MobileToken {
        var token = try read(enrollment) { _ in try Keychain.read(audience) }
        if !token.expiresSoon { return token }
        let lock = try ProcessLock(directory.appending(path: "refresh-\(audience.rawValue).lock"))
        try await lock.acquireAsync()
        defer { lock.release() }
        token = try read(enrollment) { _ in try Keychain.read(audience) }
        if !token.expiresSoon { return token }
        let next = try await enrollment.api.refresh(token)
        try read(enrollment) { _ in try Keychain.write(next, audience) }
        return next
    }
}

struct DeviceClient: Sendable {
    let enrollment: Enrollment
    let audience: Audience
    let vault: DeviceVault

    func request<T: Decodable & Sendable>(
        _ path: String, method: String = "GET", body: Data? = nil,
        query: [String: String] = [:], timeout: TimeInterval = 12, limit: Int = 256 * 1024
    ) async throws -> T {
        do {
            let token = try await vault.token(for: enrollment, audience: audience)
            let result: T = try await enrollment.api.request(path, method: method, body: body,
                bearer: token.accessToken, query: query, timeout: timeout, limit: limit)
            return try vault.read(enrollment) { _ in result }
        } catch MobileError.expired {
            try vault.clear(enrollment)
            throw MobileError.expired
        }
    }
}
