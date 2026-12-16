import SwiftUI
import WidgetKit

struct HomeProgress: View {
    let number: Double
    let total: Double
    let ring: Bool
    var showAmount = true

    var body: some View {
        let ratio = min(1, max(0, number / total))
        let summary = Text("\(number.formatted()) of \(total.formatted())")
        Group {
            if ring {
                HStack(spacing: 10) {
                    progressRing(ratio)
                    if showAmount { summary.font(.subheadline.weight(.medium)).lineLimit(1) }
                }
            } else {
                bar(ratio, summary)
            }
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(summary)
    }

    private func progressRing(_ ratio: Double) -> some View {
        GeometryReader { proxy in
            let diameter = min(proxy.size.width, proxy.size.height)
            let weight = min(5, diameter / 8)
            ZStack {
                Circle().strokeBorder(.secondary.opacity(0.2), lineWidth: weight)
                Circle().inset(by: weight / 2).trim(from: 0, to: ratio)
                    .stroke(style: StrokeStyle(lineWidth: weight, lineCap: .round))
                    .rotationEffect(.degrees(-90)).widgetAccentable()
                // Compact rings sit beside the full amount. Never squeeze
                // the percentage down to an ellipsis over the arc.
                if diameter >= 40 {
                    Text(ratio, format: .percent.precision(.fractionLength(0)))
                        .font(.system(size: min(14, diameter / 4), weight: .bold, design: .rounded))
                        .lineLimit(1).minimumScaleFactor(0.7)
                        .frame(width: diameter - 2 * weight - 4)
                }
            }
            .frame(width: diameter, height: diameter)
            .position(x: proxy.size.width / 2, y: proxy.size.height / 2)
        }
        .aspectRatio(1, contentMode: .fit)
    }

    private func bar(_ ratio: Double, _ summary: Text) -> some View {
        VStack(alignment: .leading, spacing: 3) {
            if showAmount { summary.font(.caption).lineLimit(1) }
            GeometryReader { proxy in
                Capsule().fill(.secondary.opacity(0.2))
                Capsule().frame(width: proxy.size.width * ratio).widgetAccentable()
            }.frame(height: 6)
        }.frame(minHeight: 21, maxHeight: 50, alignment: .leading)
    }
}

struct HistoryChart: View {
    let points: [Double]
    let line: Bool
    let unit: String
    var description: String?

    private var summary: String {
        let values = points.map { $0.formatted(.number.precision(.fractionLength(0...2))) }.joined(separator: ", ")
        let kind = line ? String(localized: "Line chart") : String(localized: "Bar chart")
        let heading = [kind, description].compactMap { $0 }.joined(separator: ", ")
        let series = [values, unit].filter { !$0.isEmpty }.joined(separator: " ")
        return [heading, series].joined(separator: ". ")
    }

    var body: some View {
        HistoryShape(points: points, line: line)
            .fill(.primary).widgetAccentable()
            .accessibilityElement(children: .ignore)
            .accessibilityLabel(Text(verbatim: summary))
    }
}

struct HistoryShape: Shape {
    let points: [Double]
    let line: Bool

    func path(in rect: CGRect) -> Path {
        guard !points.isEmpty, rect.width > 0, rect.height > 0 else { return Path() }
        let lower = min(0, points.min() ?? 0)
        let upper = max(0, points.max() ?? 0)
        let step = rect.width / Double(points.count)
        func y(_ n: Double) -> CGFloat {
            rect.maxY - 1 - (n - lower) / max(upper - lower, Double.ulpOfOne) * max(0, rect.height - 2)
        }
        var path = Path()
        for (i, n) in points.enumerated() {
            let x = rect.minX + step * (Double(i) + 0.5)
            if line && points.count > 1 {
                let p = CGPoint(x: x, y: y(n))
                if i == 0 { path.move(to: p) } else { path.addLine(to: p) }
            } else {
                let bar = CGRect(x: x - step * 0.39, y: min(y(n), y(0)),
                                 width: step * 0.78, height: max(1, abs(y(n) - y(0))))
                path.addRoundedRect(in: bar, cornerSize: CGSize(width: 3, height: 3))
            }
        }
        if line && points.count > 1 { return path.strokedPath(StrokeStyle(lineWidth: 2, lineCap: .round, lineJoin: .round)) }
        return path
    }
}
