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
    var schema = 1
    let enrollment: Enrollment
}

private enum Keychain {
    private static func query(_ audience: Audience) throws -> [String: Any] {
        var item: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: "com.momja.Exhibit.mobile",
            kSecAttrAccount as String: audience.rawValue,
            kSecAttrSynchronizable as String: false
        ]
        if audience == .widget {
            guard let group = Bundle.main.object(forInfoDictionaryKey: "ExhibitWidgetKeychain") as? String,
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
        guard let group = Bundle.main.object(forInfoDictionaryKey: "ExhibitAppGroup") as? String,
              let container = FileManager.default.containerURL(forSecurityApplicationGroupIdentifier: group)
        else { throw MobileError.locked }
        try self.init(directory: container.appending(path: "Exhibit", directoryHint: .isDirectory))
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
            let document = try JSONDecoder().decode(SharedDocument.self, from: data)
            guard document.schema == 1 else { throw MobileError.incompatible }
            return document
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
            let result = try body(&current)
            try save(current)
            return result
        }
    }

    #if !WIDGET_EXTENSION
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
                try FileManager.default.removeItem(at: file)
                try Keychain.remove(.app)
                try Keychain.remove(.widget)
                throw MobileError.expired
            }
            return document.enrollment
        }
    }

    func install(origin: Origin, grant: MobileGrant) throws -> Enrollment {
        try locked {
            let enrollment = Enrollment(generation: UUID(), address: origin.address, device: grant.device.id)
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
            try FileManager.default.removeItem(at: file)
            try Keychain.remove(.widget)
            #if !WIDGET_EXTENSION
            try Keychain.remove(.app)
            #endif
        }
    }

    func token(for enrollment: Enrollment, audience: Audience) async throws -> MobileToken {
        var token = try read(enrollment) { _ in try Keychain.read(audience) }
        if !token.expiresSoon { return token }
        let lock = try ProcessLock(directory.appending(path: "refresh-\(audience.rawValue).lock"))
        try await lock.acquireAsync()
        defer { lock.release() }
        token = try read(enrollment) { _ in try Keychain.read(audience) }
        if !token.expiresSoon { return token }
        let api = try enrollment.api
        var fields = api.exchangeFields
        fields["grant_type"] = "refresh_token"
        fields["refresh_token"] = token.refreshToken
        let next: MobileToken = try await api.request("/token", method: "POST", body: Wire.encode(fields), timeout: 5)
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
