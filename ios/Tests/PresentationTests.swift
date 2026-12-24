import SwiftUI
import XCTest
@testable import Jigsmith

@MainActor
final class PresentationTests: XCTestCase {
    func testServerReturnAtAnyCursorPositionAndMultilinePaste() {
        let address = "https://example.org:8443"
        for index in Array(address.indices) + [address.endIndex] {
            var edit = address
            edit.insert("\n", at: index)
            XCTAssertTrue(ConnectView.isReturnEdit(from: address, to: edit))
        }
        XCTAssertFalse(ConnectView.isReturnEdit(from: "", to: address + "\n"))
        XCTAssertFalse(ConnectView.isReturnEdit(from: address, to: address + "\nother"))
        XCTAssertFalse(ConnectView.isReturnEdit(from: address, to: address + "\n\n"))
        XCTAssertFalse(ConnectView.isReturnEdit(from: address, to: address + "/"))
    }

    func testBackgroundSnapshotCoversPresentedContentAndKeepsTheDraft() throws {
        let first = UIView(frame: CGRect(x: 0, y: 0, width: 320, height: 600))
        let second = UIView(frame: first.bounds)
        let draft = UITextField(frame: first.bounds)
        draft.text = "Unsaved tool name"
        first.addSubview(draft)
        let privacy = WindowPrivacy()
        privacy.cover(first)
        privacy.cover(second)
        privacy.cover(first)
        XCTAssertEqual(first.subviews.count, 2)
        let surface = try XCTUnwrap(first.subviews.last as? UIImageView)
        XCTAssertNotNil(surface.image)
        XCTAssertEqual(surface.backgroundColor?.cgColor.alpha, 1)
        XCTAssertEqual(surface.frame, first.bounds)
        first.frame.size = CGSize(width: 720, height: 400)
        XCTAssertEqual(surface.frame, first.bounds)
        privacy.uncover()
        XCTAssertTrue(second.subviews.isEmpty)
        XCTAssertEqual(first.subviews, [draft])
        XCTAssertEqual(draft.text, "Unsaved tool name")
    }

    private func example(empty: Bool = false, items: [HomeItem]? = nil) throws -> HomeProjection {
        let items = items ?? [
            HomeItem(kind: .metric, unit: "أكواب", number: 7, total: 10),
            HomeItem(kind: .button, control: .init(op: .increment, label: "أضف كوب ماء إلى سجل اليوم", preview: 1))
        ]
        let layouts = Dictionary(uniqueKeysWithValues: HomeSize.allCases.map { ($0.rawValue, items) })
        let time = Date.now.seconds
        return try HomeProjection(.init(
            title: "متابعة شرب الماء خلال الأسبوع في المنزل والعمل", empty: "No entries yet",
            status: empty ? .empty : .ready, headSeq: 1, accessGeneration: 1, dataGeneration: 1,
            stateUpdated: 0, issuedAt: time, refreshAfter: time + 1800, staleAfter: time + 3600,
            validUntil: time + 86400, zone: "UTC", freshness: String(repeating: "a", count: 64),
            layouts: empty ? [:] : layouts))
    }

    func testMissingSymbolUsesVisibleFallback() throws {
        func render(_ items: [HomeItem]) throws -> Data {
            let card = HomePanel(value: try example(items: items), size: .small)
                .frame(width: 155, height: 155)
            let renderer = ImageRenderer(content: card)
            renderer.scale = 2
            return try XCTUnwrap(renderer.uiImage?.pngData())
        }

        let fallback = try render([HomeItem(kind: .symbol, symbol: "circle.fill")])
        XCTAssertEqual(try render([HomeItem(kind: .symbol, symbol: "jigsmith.missing.glyph")]), fallback)
        XCTAssertNotEqual(try render([HomeItem(kind: .symbol, symbol: "drop.fill")]), fallback)
        XCTAssertNotEqual(try render([HomeItem(kind: .space)]), fallback)
    }

    func testLongRightToLeftLabelsAndEmptyStates() throws {
        for empty in [false, true] {
            let value = try example(empty: empty)
            for size in HomeSize.allCases {
                let card = HomePanel(value: value, size: size, simulate: { _ in })
                    .padding(size == .small ? 14 : 16)
                    .frame(width: size.previewSize.width, height: size.previewSize.height)
                    .background(Color.paper).foregroundStyle(.ink)
                    .environment(\.locale, Locale(identifier: "ar"))
                    .environment(\.layoutDirection, .rightToLeft)
                    .environment(\.colorScheme, empty ? .light : .dark)
                    .dynamicTypeSize(.xxxLarge)
                let renderer = ImageRenderer(content: card)
                renderer.scale = 2
                let image = try XCTUnwrap(renderer.uiImage)
                XCTAssertEqual(image.size, size.previewSize)
                let attachment = XCTAttachment(image: image)
                attachment.name = (empty ? "No data · " : "RTL · ") + size.rawValue
                attachment.lifetime = .keepAlways
                add(attachment)
            }
        }
    }

    func testUnavailableControlsAndLargeAmounts() throws {
        let value = try example(items: [
            HomeItem(kind: .metric, unit: "miles", number: 1_234_567.89, total: 5_000_000, digits: 2),
            HomeItem(kind: .button, control: .init(op: .increment, label: "Log another mile", preview: 1))
        ])
        let summary = try XCTUnwrap(LibrarySample(value))
        XCTAssertTrue(summary.text.contains(1_234_567.89.formatted(.number.precision(.fractionLength(2)))))
        XCTAssertTrue(summary.text.contains(5_000_000.formatted()))
        XCTAssertTrue(summary.text.hasSuffix(" miles"))
        XCTAssertEqual(summary.text, value.layouts["small"]?.first?.metricLabel)
        for size in [HomeSize.small, .medium] {
            let card = HomePanel(value: value, size: size, stale: true)
                .padding(15)
                .frame(width: size.previewSize.width, height: size.previewSize.height)
                .background(Color.paper).foregroundStyle(.ink)
                .dynamicTypeSize(.xxxLarge)
            let renderer = ImageRenderer(content: card)
            renderer.scale = 2
            let image = try XCTUnwrap(renderer.uiImage)
            XCTAssertEqual(image.size, size.previewSize)
            let attachment = XCTAttachment(image: image)
            attachment.name = "Unavailable · " + size.rawValue
            attachment.lifetime = .keepAlways
            add(attachment)
        }
    }

    // Record cost without enforcing a machine-specific time limit in CI.
    func testProjectionRenderTimes() throws {
        let path = try XCTUnwrap(Bundle(for: Self.self).url(forResource: "water-projection", withExtension: "json"))
        let data = try Data(contentsOf: path)
        var report = [String]()
        for size in HomeSize.allCases {
            var times = [Double]()
            for _ in 0..<11 {
                let elapsed = try ContinuousClock().measure {
                    try autoreleasepool {
                        let value = try Wire.decode(HomeProjection.self, from: data)
                        let card = HomePanel(value: value, size: size).padding(15)
                            .frame(width: size.previewSize.width, height: size.previewSize.height)
                            .background(Color.paper)
                        let renderer = ImageRenderer(content: card)
                        renderer.scale = 2
                        let image = try XCTUnwrap(renderer.uiImage)
                        XCTAssertEqual(image.size, size.previewSize)
                    }
                }
                let parts = elapsed.components
                times.append(Double(parts.seconds) * 1000 + Double(parts.attoseconds) / 1e15)
            }
            times.sort()
            let format = FloatingPointFormatStyle<Double>.number.precision(.fractionLength(2))
            report.append("\(size.rawValue) median \(times[5].formatted(format)) ms, max \(times[10].formatted(format)) ms")
        }
        let result = XCTAttachment(string: report.joined(separator: "\n"))
        result.name = "Projection decode and 2x render in milliseconds, 11 iterations"
        result.lifetime = .keepAlways
        add(result)
    }
}
