import SwiftUI
import UIKit
import WidgetKit

extension HomeSize {
    var isTall: Bool { self == .large || self == .extraLarge }
    var previewSize: CGSize {
        switch self {
        case .small: CGSize(width: 155, height: 155)
        case .medium: CGSize(width: 329, height: 155)
        case .large: CGSize(width: 329, height: 345)
        case .extraLarge: CGSize(width: 650, height: 310)
        }
    }

    var label: LocalizedStringResource {
        switch self {
        case .small: "Small"
        case .medium: "Medium"
        case .large: "Large"
        case .extraLarge: "Extra large"
        }
    }
}

/// The logo redrawn for sizes under 48 points (docs/brand/BRANDING.md). A tinted
/// image uses its alpha mask, which would make every block one color, so
/// accented mode keeps the blocks' own contrast.
struct WidgetMark: View {
    @Environment(\.widgetRenderingMode) private var mode
    let side: CGFloat

    var body: some View {
        let mark = Image(.jigsmithIcon).resizable()
        Group {
            if mode == .fullColor {
                mark
            } else if #available(iOS 18, *), mode == .accented {
                mark.widgetAccentedRenderingMode(.desaturated)
            }
        }
        .scaledToFit().frame(width: side, height: side)
        .accessibilityHidden(true)
    }
}

/// Rendering has no access to a client, a credential or a storage key.
/// In-app previews have no binding. Their controls can only call simulate.
struct HomePanel: View {
    @Environment(\.dynamicTypeSize) private var typeSize
    let value: HomeProjection
    let size: HomeSize
    var binding: String?
    var notice: WidgetNotice?
    var stale = false
    var simulate: ((HomeControl) -> Void)?

    // Reserve a second line for a localized save time on a small widget.
    // Give the primary value and control first use of the larger text.
    private var compactSource: Bool { size == .small && value.source != nil }
    private var statusSize: DynamicTypeSize { compactSource ? .large : .accessibility5 }
    private var spacing: CGFloat { compactSource ? 1 : (size.isTall ? 9 : 4) }

    private var canWrite: Bool {
        !stale && value.status == .ready &&
            ![.pending, .throttled, .outOfDate, .paused, .locked, .update].contains(notice)
    }

    var body: some View {
        // A valid layout can still be too tall for a particular placement.
        // Never show a clipped control or leave an invisible tap target.
        ViewThatFits(in: .vertical) {
            content
            if typeSize > .large {
                content.dynamicTypeSize(...DynamicTypeSize.large)
            }
            VStack(alignment: .leading, spacing: 5) {
                heading
                Text("This layout doesn’t fit. Show fewer items in Jigsmith.")
                    .font(.caption)
            }
            .dynamicTypeSize(...DynamicTypeSize.xxLarge)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .leading)
        .minimumScaleFactor(0.75)
        .monospacedDigit()
        // An intent updates every placement. Cross-fading overlapping
        // reloads can leave the previous value blurred on SpringBoard.
        .contentTransition(.identity)
        .animation(nil, value: value.freshness)
    }

    private var content: some View {
        let items = value.layouts[size.rawValue] ?? []
        return VStack(alignment: .leading, spacing: spacing) {
            heading.dynamicTypeSize(...statusSize)
            if value.status == .repair {
                Label("Check saved data in Jigsmith", systemImage: "wrench.and.screwdriver")
                    .font(.callout)
            } else if items.isEmpty {
                Text(verbatim: value.empty).font(.callout).lineLimit(size.isTall ? 6 : 3)
            } else {
                let context = HomeRender(value: value, size: size, binding: canWrite ? binding : nil,
                                         simulate: canWrite ? simulate : nil)
                ForEach(items.indices, id: \.self) { index in
                    HomeElement(item: items[index], context: context)
                }
            }
            if let source = value.source {
                sourceTime(source)
                    .font(.caption2).foregroundStyle(.mutedInk)
                    .dynamicTypeSize(...statusSize)
                    .lineLimit(size == .small ? 2 : 1)
                    .fixedSize(horizontal: false, vertical: true)
                    .layoutPriority(1)
            } else if size.isTall, value.stateUpdated > 0 {
                Text("Updated \(savedTime(value.stateUpdated))")
                    .font(.caption2).foregroundStyle(.mutedInk).lineLimit(1)
            }
        }
    }

    // WidgetKit can keep a relative label frozen between redraws. An
    // absolute local timestamp stays true for the lifetime of the entry.
    private func savedTime(_ seconds: Int64) -> Text {
        let date = Date(epoch: seconds)
        if size == .small {
            return Text(date, format: .dateTime.year(.twoDigits).month(.defaultDigits).day().hour().minute())
        }
        return Text(date, format: .dateTime.year().month().day().hour().minute())
    }

    private func sourceTime(_ source: HomeProjection.Source) -> Text {
        guard source.lastSuccess > 0 else {
            return source.multiple ? Text("Waiting for sources") : Text("No refresh yet")
        }
        let date = savedTime(source.lastSuccess)
        return source.multiple ? Text("Oldest · \(date)") : Text("Saved \(date)")
    }

    @ViewBuilder private var heading: some View {
        HStack(spacing: 4) {
            if size != .small || (notice == nil && !stale && value.source?.failed != true) {
                let title = Text(verbatim: value.title).font(.subheadline.weight(.semibold))
                    .lineLimit(size.isTall ? 2 : 1)
                if let binding, size != .small, let url = JigsmithHome.route(binding).url {
                    Link(destination: url) { title }
                        .accessibilityHint("Open this artifact in Jigsmith")
                } else { title }
            }
            if let notice {
                Text(notice.text).font(.caption.weight(.medium)).layoutPriority(2)
            } else if stale {
                Label("Out of date", systemImage: "clock").font(.caption).layoutPriority(2)
            } else if value.source?.failed == true {
                Text("Refresh failed").font(.caption.weight(.medium)).layoutPriority(2)
            }
            Spacer(minLength: 0)
            if size != .small {
                WidgetMark(side: 16)
            }
        }
        .foregroundStyle(.mutedInk).lineLimit(1)
    }
}

private struct HomeRender {
    let value: HomeProjection
    let size: HomeSize
    let binding: String?
    let simulate: ((HomeControl) -> Void)?
}

private struct HomeElement: View {
    let item: HomeItem
    let context: HomeRender
    var showsAmount = true
    private var tall: Bool { context.size.isTall }
    private var children: [HomeItem] { item.children ?? [] }

    @ViewBuilder var body: some View {
        switch item.kind {
        case .text:
            Text(verbatim: item.text ?? "")
                .font(item.emphasis == "strong" ? .headline : item.emphasis == "secondary" ? .caption : .subheadline)
                .foregroundStyle(item.emphasis == "secondary" ? Color.mutedInk : Color.ink)
                .lineLimit(tall ? 3 : 1)
        case .symbol:
            if let symbol = item.symbol {
                // A server can learn a new SF Symbol before this OS ships it.
                let name = UIImage(systemName: symbol) == nil ? "circle.fill" : symbol
                Image(systemName: name).widgetAccentable()
                    .accessibilityLabel(Text(verbatim: item.description ?? ""))
                    .accessibilityHidden(item.description == nil)
            }
        case .metric:
            // Measure the unit with the amount. Otherwise a wide fraction
            // can use the entire proposal and silently hide the unit.
            ViewThatFits(in: .horizontal) {
                inlineMetric(compact: false)
                inlineMetric(compact: true)
                VStack(alignment: .leading, spacing: 0) {
                    amount(compact: true, condensed: true)
                    if let unit = item.unit { Text(verbatim: unit).font(.caption) }
                }
            }
            .lineLimit(1)
            // Let flexible metrics share height with a button and a two-line save time.
            .frame(idealHeight: 18, maxHeight: .infinity, alignment: .leading)
            .accessibilityElement(children: .ignore)
            .accessibilityLabel(Text(verbatim: item.metricLabel ?? ""))
        case .date, .countdown:
            if let date = HomeDate.parse(item.text ?? "", zone: context.value.zone) {
                Text(date, style: item.kind == .countdown ? .relative : .date)
                    .font(.headline).lineLimit(1)
            }
        case .progress:
            // A ring is flexible. Measuring it as a square as wide as the whole
            // panel would displace a neighboring metric or button.
            HomeProgress(number: item.number ?? 0, total: item.total ?? 1, ring: item.style == "ring", showAmount: showsAmount)
                .frame(idealHeight: 22)
        case .chart:
            HistoryChart(points: item.points ?? [], line: item.style == "line",
                         unit: item.unit ?? "", description: item.description)
                .frame(minHeight: 18, maxHeight: .infinity)
        case .list:
            let rows = item.rows ?? []
            VStack(alignment: .leading, spacing: 0) {
                ForEach(rows) { row in
                    if let control = row.control {
                        HomeAction(control: control, context: context, row: row.text)
                    } else {
                        HStack {
                            if let checked = row.checked {
                                Image(systemName: checked ? "checkmark.circle.fill" : "circle")
                                    .accessibilityLabel(checked ? "Completed" : "Open")
                            }
                            Text(verbatim: row.text).lineLimit(1)
                        }
                        .font(.subheadline)
                        .frame(maxHeight: 42)
                        .accessibilityElement(children: .combine)
                    }
                }
            }
            .frame(maxHeight: .infinity, alignment: .leading)
        case .button, .toggle:
            if let control = item.control { HomeAction(control: control, context: context) }
        case .stack:
            if item.axis == "horizontal" {
                HStack(spacing: CGFloat(item.spacing ?? 6)) { nested }
            } else {
                VStack(alignment: .leading, spacing: CGFloat(item.spacing ?? 6)) { nested }
            }
        case .space: Spacer(minLength: 0)
        }
    }

    private func inlineMetric(compact: Bool) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: item.unit == "%" ? 0 : 4) {
            amount(compact: compact)
            if let unit = item.unit { Text(verbatim: unit).font(tall ? .headline : .subheadline) }
        }
    }

    // Mirror the surrounding label, but keep the fraction in reading order.
    // VoiceOver always gets the full number, even when the display abbreviates it.
    private func amount(compact: Bool, condensed: Bool = false) -> some View {
        let font: Font.TextStyle = condensed ? .body : (tall ? .largeTitle : .title)
        let short = FloatingPointFormatStyle<Double>.number.notation(.compactName).precision(.fractionLength(0...1))
        return HStack(alignment: .firstTextBaseline, spacing: 4) {
            Text(item.number ?? 0, format: compact ? short : .number.precision(.fractionLength(item.digits ?? 0)))
                .font(.system(font, design: .rounded, weight: .semibold))
                .widgetAccentable()
            if let total = item.total {
                Text("/").foregroundStyle(.mutedInk)
                Text(total, format: compact ? short : .number)
                    .font(tall ? .title2 : .body).foregroundStyle(.mutedInk)
            }
        }
        .environment(\.layoutDirection, .leftToRight)
    }

    private var nested: some View {
        ForEach(children.indices, id: \.self) { index in
            let child = children[index]
            let repeated = child.kind == .progress && children.contains {
                $0.kind == .metric && $0.number == child.number && $0.total == child.total
            }
            HomeElement(item: child, context: context, showsAmount: !repeated)
        }
    }
}

private struct HomeAction: View {
    @Environment(\.widgetRenderingMode) private var mode
    let control: HomeControl
    let context: HomeRender
    var row: String?

    @ViewBuilder var body: some View {
        if let id = context.binding, JigsmithHome.useAppControls, let url = JigsmithRoute.binding(id, .tool).url {
            Link(destination: url) {
                HStack(spacing: 4) {
                    if control.op == .setBoolean { rowLabel } else { title }
                    Image(systemName: "arrow.up.forward.app").accessibilityHidden(true)
                }
                .frame(maxWidth: .infinity, minHeight: 32, maxHeight: 44)
            }
            .accessibilityHint("Open Jigsmith to choose and confirm a change.")
        } else if control.op == .setBoolean {
            toggle.toggleStyle(.button).buttonStyle(.plain)
        } else if mode != .fullColor {
            button.buttonStyle(.plain)
        } else {
            button.buttonStyle(.borderedProminent).tint(.linkInk).buttonBorderShape(.capsule)
        }
    }

    @ViewBuilder private var toggle: some View {
        if let id = context.binding, let claim = ActionClaim(control, on: context.value) {
            let intent = SetWidgetFlag(id, claim)
            Toggle(isOn: control.checked == true, intent: intent) { rowLabel }
        } else if let simulate = context.simulate {
            Button { simulate(control) } label: { rowLabel }
        } else {
            rowLabel.accessibilityHint("Unavailable")
        }
    }

    private var rowLabel: some View {
        HStack(spacing: 7) {
            Image(systemName: control.checked == true ? "checkmark.circle.fill" : "circle")
                .font(.title3).widgetAccentable().accessibilityHidden(true)
            Text(verbatim: row ?? control.label).strikethrough(control.checked == true)
                .font(.subheadline.weight(.medium)).lineLimit(context.size == .small ? 3 : 1)
        }
        .frame(maxWidth: .infinity, minHeight: 32, maxHeight: 44, alignment: .leading)
        .contentShape(Rectangle())
        .accessibilityValue(control.checked == true ? "Completed" : "Open")
    }

    @ViewBuilder private var button: some View {
        if let id = context.binding, let claim = ActionClaim(control, on: context.value) {
            if control.op == .append {
                let intent = RecordWidgetEvent(id, claim)
                Button(intent: intent) { label }
            } else {
                let intent = AddWidgetValue(id, claim)
                Button(intent: intent) { label }
            }
        } else if let simulate = context.simulate {
            Button { simulate(control) } label: { label }
        } else {
            // Keep stale and simulated values readable without presenting
            // an active control or relying on the disabled system tint.
            title.foregroundStyle(mode == .fullColor ? Color.mutedInk : Color.primary)
                .frame(maxWidth: .infinity, minHeight: 42)
                .accessibilityValue("Unavailable")
        }
    }

    private var title: some View {
        ViewThatFits(in: .horizontal) {
            Text(verbatim: control.label).font(.subheadline.weight(.semibold)).lineLimit(1)
            Text(verbatim: control.label).font(.caption.weight(.semibold))
                .lineLimit(2).multilineTextAlignment(.center).minimumScaleFactor(0.75)
        }
    }

    @ViewBuilder private var label: some View {
        if mode == .fullColor {
            title.foregroundStyle(.paper).frame(maxWidth: .infinity, minHeight: 28)
        } else {
            // Tinted and Clear can flatten a solid fill and its label to the
            // same color. Leave the backdrop visible through the button.
            title.foregroundStyle(.primary).padding(.horizontal, 8)
                .frame(maxWidth: .infinity, minHeight: 42)
                .overlay { Capsule().strokeBorder(.primary, lineWidth: 1.5) }
                .contentShape(Capsule())
        }
    }
}

/// A synthetic gallery card. It contains no approved title or action.
struct HomeExample: View {
    let size: HomeSize

    var body: some View {
        VStack(alignment: .leading, spacing: 5) {
            Label("Example", systemImage: "book").font(.subheadline.weight(.medium))
            Text("75%").font(.system(.title, design: .rounded, weight: .semibold))
                .frame(maxHeight: .infinity).widgetAccentable()
            HomeProgress(number: 3, total: 4, ring: false)
            if size.isTall {
                Text("Last 7 days").font(.caption).foregroundStyle(.secondary)
                HistoryChart(points: [2, 5, 4, 3, 7, 4, 8], line: false, unit: String(localized: "pages"))
            }
        }.lineLimit(1).minimumScaleFactor(0.75)
    }
}
