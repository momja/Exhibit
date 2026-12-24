import Foundation
import Network

/// Prepare the runner's copy of App.plist using the same origin rules as sign-in.
@main
struct ConfigureWebsite {
    static func main() throws {
        guard CommandLine.arguments.count == 2 else {
            print("Usage: configure-website <app Info.plist>")
            exit(1)
        }
        guard let value = ProcessInfo.processInfo.environment["JIGSMITH_WEBSITE_URL"], !value.isEmpty else { return }
        guard let website = Origin(value), validHost(website) else {
            print("JIGSMITH_WEBSITE_URL must be an HTTPS origin without credentials, a path, query or fragment.")
            exit(1)
        }
        let path = URL(filePath: CommandLine.arguments[1])
        let data = try Data(contentsOf: path)
        guard var plist = try PropertyListSerialization.propertyList(from: data, format: nil) as? [String: Any] else {
            print("Expected a property list dictionary.")
            exit(1)
        }
        plist["JigsmithWebsiteURL"] = website.address
        try PropertyListSerialization.data(fromPropertyList: plist, format: .xml, options: 0)
            .write(to: path, options: .atomic)
    }

    // URLComponents permits punctuation in registered names, including
    // build-setting references that Xcode would expand in the app plist.
    private static func validHost(_ website: Origin) -> Bool {
        guard let host = website.url.host() else { return false }
        if website.address.hasPrefix("https://[") { return IPv6Address(host) != nil }
        return host.utf8.count <= 253 && host.split(separator: ".", omittingEmptySubsequences: false).allSatisfy { label in
            (1...63).contains(label.utf8.count) && !label.hasPrefix("-") && !label.hasSuffix("-") &&
            label.allSatisfy { $0.isASCII && ($0.isLetter || $0.isNumber || $0 == "-") }
        }
    }
}
