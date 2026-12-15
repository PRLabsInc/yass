import AppKit
import SwiftUI

private func dynamic(_ light: NSColor, _ dark: NSColor) -> Color {
    Color(nsColor: NSColor(name: nil) { $0.bestMatch(from: [.darkAqua, .aqua]) == .darkAqua ? dark : light })
}

enum Theme {
    static let bg = dynamic(NSColor(srgbRed: 1.0000, green: 1.0000, blue: 1.0000, alpha: 1), NSColor(srgbRed: 0.0000, green: 0.0000, blue: 0.0000, alpha: 1))
    static let card = dynamic(NSColor(srgbRed: 1.0000, green: 1.0000, blue: 1.0000, alpha: 1), NSColor(srgbRed: 0.0431, green: 0.0471, blue: 0.0549, alpha: 1))
    static let hover = dynamic(NSColor(srgbRed: 0.9451, green: 0.9529, blue: 0.9647, alpha: 1), NSColor(srgbRed: 0.0824, green: 0.0902, blue: 0.1020, alpha: 1))
    static let text = dynamic(NSColor(srgbRed: 0.0863, green: 0.0941, blue: 0.1137, alpha: 1), NSColor(srgbRed: 0.9137, green: 0.9176, blue: 0.9294, alpha: 1))
    static let text2 = dynamic(NSColor(srgbRed: 0.3647, green: 0.3922, blue: 0.4392, alpha: 1), NSColor(srgbRed: 0.6039, green: 0.6314, blue: 0.6784, alpha: 1))
    static let text3 = dynamic(NSColor(srgbRed: 0.4196, green: 0.4431, blue: 0.4863, alpha: 1), NSColor(srgbRed: 0.4196, green: 0.4431, blue: 0.4863, alpha: 1))
    static let line = dynamic(NSColor(srgbRed: 0.9255, green: 0.9333, blue: 0.9451, alpha: 1), NSColor(srgbRed: 0.0980, green: 0.1059, blue: 0.1216, alpha: 1))
    static let ghostLine = dynamic(NSColor(srgbRed: 0.8353, green: 0.8510, blue: 0.8745, alpha: 1), NSColor(srgbRed: 0.2275, green: 0.2392, blue: 0.2588, alpha: 1))
    static let accent = dynamic(NSColor(srgbRed: 0.7608, green: 0.3373, blue: 0.1059, alpha: 1), NSColor(srgbRed: 0.9412, green: 0.5020, blue: 0.2471, alpha: 1))
    static let tint = dynamic(NSColor(srgbRed: 0.7608, green: 0.3373, blue: 0.1059, alpha: 0.12), NSColor(srgbRed: 0.9412, green: 0.5020, blue: 0.2471, alpha: 0.18))
    static let ok = dynamic(NSColor(srgbRed: 0.1059, green: 0.4980, blue: 0.2941, alpha: 1), NSColor(srgbRed: 0.4353, green: 0.8275, blue: 0.6118, alpha: 1))
    static let bad = dynamic(NSColor(srgbRed: 0.7020, green: 0.1490, blue: 0.1176, alpha: 1), NSColor(srgbRed: 1.0000, green: 0.5412, blue: 0.5020, alpha: 1))

    static let codeKeyword = dynamic(NSColor(srgbRed: 0.5216, green: 0.2314, blue: 0.6902, alpha: 1), NSColor(srgbRed: 0.7882, green: 0.6000, blue: 0.9569, alpha: 1))
    static let codeNumber = dynamic(NSColor(srgbRed: 0.0471, green: 0.3882, blue: 0.6745, alpha: 1), NSColor(srgbRed: 0.4667, green: 0.7255, blue: 0.9843, alpha: 1))
    static let codeName = dynamic(NSColor(srgbRed: 0.0353, green: 0.4118, blue: 0.4314, alpha: 1), NSColor(srgbRed: 0.4000, green: 0.8196, blue: 0.8353, alpha: 1))
    static let added = dynamic(NSColor(srgbRed: 0.1059, green: 0.4980, blue: 0.2941, alpha: 0.10), NSColor(srgbRed: 0.4353, green: 0.8275, blue: 0.6118, alpha: 0.16))
    static let removed = dynamic(NSColor(srgbRed: 0.7020, green: 0.1490, blue: 0.1176, alpha: 0.09), NSColor(srgbRed: 1.0000, green: 0.5412, blue: 0.5020, alpha: 0.16))

    static func code(_ kind: String?) -> Color {
        switch kind {
        case "k": return codeKeyword
        case "s": return ok
        case "n": return codeNumber
        case "f": return codeName
        case "c": return text3
        default: return text
        }
    }

    static func display(_ size: CGFloat) -> Font { .system(size: size, weight: .medium) }
    static func mono(_ size: CGFloat) -> Font { .system(size: size, weight: .regular, design: .monospaced) }

    static func status(_ s: String) -> Color {
        switch s {
        case "running", "ok", "done": return ok
        case "fail", "failed", "error": return bad
        case "warn", "starting", "creating": return accent
        default: return text3
        }
    }
}

struct PrimaryPill: ButtonStyle {
    @Environment(\.isEnabled) private var enabled
    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .font(.system(size: 13, weight: .medium))
            .foregroundStyle(Color.white)
            .padding(.horizontal, 16)
            .frame(height: 34)
            .background(RoundedRectangle(cornerRadius: 8).fill(Theme.accent.opacity(enabled ? (configuration.isPressed ? 0.8 : 1) : 0.4)))
            .contentShape(RoundedRectangle(cornerRadius: 8))
    }
}

struct GhostPill: ButtonStyle {
    var tint: Color = Theme.text
    @Environment(\.isEnabled) private var enabled
    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .font(.system(size: 13))
            .foregroundStyle(tint.opacity(enabled ? 1 : 0.4))
            .padding(.horizontal, 13)
            .frame(height: 30)
            .background(RoundedRectangle(cornerRadius: 8).strokeBorder(Theme.ghostLine, lineWidth: 1))
            .opacity(configuration.isPressed ? 0.6 : 1)
            .contentShape(RoundedRectangle(cornerRadius: 8))
    }
}

struct Segments<T: Hashable>: View {
    let items: [T]
    let selected: T
    let title: (T) -> String
    let pick: (T) -> Void
    var body: some View {
        HStack(spacing: 0) {
            ForEach(items, id: \.self) { t in
                Button { pick(t) } label: {
                    Text(title(t)).font(.system(size: 13))
                        .foregroundStyle(selected == t ? Theme.text : Theme.text2)
                        .padding(.horizontal, 12).frame(height: 28)
                        .background(RoundedRectangle(cornerRadius: 6).fill(selected == t ? Theme.tint : .clear))
                        .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
            }
        }
        .padding(2)
        .background(RoundedRectangle(cornerRadius: 8).strokeBorder(Theme.line, lineWidth: 1))
    }
}

struct Hairline: View {
    var body: some View { Rectangle().fill(Theme.line).frame(height: 1) }
}

struct Dot: View {
    let status: String
    var body: some View { Circle().fill(Theme.status(status)).frame(width: 7, height: 7) }
}

struct PulseDot: View {
    @State private var on = false
    @Environment(\.accessibilityReduceMotion) private var still
    var body: some View {
        ZStack {
            Circle().stroke(Theme.ok, lineWidth: 1.5).frame(width: 7, height: 7)
                .scaleEffect(on ? 2.6 : 1).opacity(on ? 0 : 0.7)
            Circle().fill(Theme.ok).frame(width: 7, height: 7)
        }
        .frame(width: 7, height: 7)
        .help("running")
        .onAppear {
            guard !still else { return }
            withAnimation(.easeOut(duration: 1.6).repeatForever(autoreverses: false)) { on = true }
        }
    }
}

struct PageHeader<Trailing: View>: View {
    let title: String
    let subtitle: String
    @ViewBuilder var trailing: Trailing
    var body: some View {
        HStack(alignment: .bottom) {
            VStack(alignment: .leading, spacing: 6) {
                Text(title).font(Theme.display(30)).foregroundStyle(Theme.text)
                Text(subtitle).font(.system(size: 14)).foregroundStyle(Theme.text2)
            }
            Spacer()
            trailing
        }
        .padding(.bottom, 18)
    }
}

struct Fact: View {
    let label: String
    let value: String
    var body: some View {
        VStack(alignment: .leading, spacing: 3) {
            Text(label).font(.system(size: 12)).foregroundStyle(Theme.text3)
            Text(value).font(Theme.mono(13)).foregroundStyle(Theme.text).textSelection(.enabled)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

struct SectionTitle: View {
    let text: String
    var body: some View {
        Text(text).font(.system(size: 16, weight: .medium)).foregroundStyle(Theme.text).padding(.top, 24).padding(.bottom, 10)
    }
}

struct ProviderBadge: View {
    let host: HostInfo?
    @Environment(\.colorScheme) private var scheme

    var body: some View {
        if let host, let name = host.providerName, !name.isEmpty {
            HStack(spacing: 7) {
                if let id = host.provider, let url = Bundle.main.url(forResource: id, withExtension: "png", subdirectory: "providers"), let img = NSImage(contentsOf: url) {
                    Image(nsImage: img).resizable().interpolation(.high).scaledToFit().frame(width: 16, height: 16)
                        .padding(3).background(scheme == .dark ? Color.white : Color.clear, in: RoundedRectangle(cornerRadius: 5))
                } else if host.provider == "mac" {
                    Image(systemName: "laptopcomputer").font(.system(size: 12)).foregroundStyle(Theme.text2).frame(width: 22)
                }
                Text(host.provider == "mac" ? "This Mac" : name).font(.system(size: 12)).foregroundStyle(Theme.text2).lineLimit(1)
            }
            .help(name)
        }
    }
}

struct Card<Content: View>: View {
    @ViewBuilder var content: Content
    var body: some View {
        VStack(alignment: .leading, spacing: 0) { content }
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(RoundedRectangle(cornerRadius: 12).fill(Theme.card))
            .clipShape(RoundedRectangle(cornerRadius: 12))
            .overlay(RoundedRectangle(cornerRadius: 12).strokeBorder(Theme.line, lineWidth: 1))
    }
}

struct Row<Trailing: View>: View {
    let title: String
    var note: String = ""
    var extra: String = ""
    var last = false
    @ViewBuilder var trailing: Trailing
    var body: some View {
        VStack(spacing: 0) {
            HStack(alignment: .center, spacing: 12) {
                VStack(alignment: .leading, spacing: 3) {
                    Text(title).font(.system(size: 13, weight: .medium)).foregroundStyle(Theme.text)
                    if !note.isEmpty { Text(note).font(.system(size: 13)).foregroundStyle(Theme.text2).fixedSize(horizontal: false, vertical: true) }
                    if !extra.isEmpty { Text(extra).font(.system(size: 12)).foregroundStyle(Theme.text3).fixedSize(horizontal: false, vertical: true) }
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                trailing
            }
            .padding(.horizontal, 16).padding(.vertical, 13)
            if !last { Rectangle().fill(Theme.line).frame(height: 1) }
        }
    }
}

struct FactRow<Value: View>: View {
    let name: String
    var last = false
    @ViewBuilder var value: Value
    var body: some View {
        VStack(spacing: 0) {
            HStack(spacing: 12) {
                Text(name).font(.system(size: 13)).foregroundStyle(Theme.text2)
                Spacer()
                value
            }
            .padding(.horizontal, 16).padding(.vertical, 11)
            if !last { Rectangle().fill(Theme.line).frame(height: 1) }
        }
    }
}

struct Switch: View {
    let on: Bool
    let flip: () -> Void
    var body: some View {
        Button(action: flip) {
            ZStack(alignment: on ? .trailing : .leading) {
                Capsule().fill(on ? Theme.accent : Theme.ghostLine).frame(width: 38, height: 22)
                Circle().fill(Color.white).frame(width: 18, height: 18).padding(2)
            }
            .animation(.easeOut(duration: 0.12), value: on)
        }
        .buttonStyle(.plain)
        .accessibilityAddTraits(on ? .isSelected : [])
    }
}

struct Block<Content: View>: View {
    let title: String
    var note: String = ""
    @ViewBuilder var content: Content
    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            VStack(alignment: .leading, spacing: 3) {
                Text(title).font(.system(size: 16, weight: .medium)).foregroundStyle(Theme.text)
                if !note.isEmpty { Text(note).font(.system(size: 13)).foregroundStyle(Theme.text2) }
            }
            content
        }
        .padding(.top, 26)
    }
}

struct Column<Content: View>: View {
    @ViewBuilder var content: Content
    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 0) { content }
                .frame(maxWidth: 720, alignment: .leading)
                .frame(maxWidth: .infinity)
                .padding(.bottom, 40)
        }
    }
}

struct Field: View {
    let label: String
    var hint: String = ""
    @Binding var text: String
    var secure = false
    var body: some View {
        VStack(alignment: .leading, spacing: 5) {
            Text(label).font(.system(size: 12)).foregroundStyle(Theme.text2)
            Group {
                if secure { SecureField(hint, text: $text) } else { TextField(hint, text: $text) }
            }
            .textFieldStyle(.plain)
            .font(.system(size: 13))
            .padding(.horizontal, 10).frame(height: 34)
            .background(RoundedRectangle(cornerRadius: 8).strokeBorder(Theme.ghostLine, lineWidth: 1))
        }
    }
}

struct AIBadge: View {
    let provider: String
    @Environment(\.colorScheme) private var scheme
    var body: some View {
        HStack(spacing: 8) {
            if let image = logo {
                Image(nsImage: image).resizable().interpolation(.high).frame(width: 18, height: 18)
            }
            Text(AIProvider.name(provider)).font(.system(size: 13, weight: .medium))
        }
    }
    private var logo: NSImage? {
        let base = Bundle.main.resourceURL?.appendingPathComponent("ai")
        let dark = base?.appendingPathComponent(provider + "-dark.png")
        let light = base?.appendingPathComponent(provider + ".png")
        let image = (scheme == .dark ? dark.flatMap { NSImage(contentsOf: $0) } : nil) ?? light.flatMap { NSImage(contentsOf: $0) }
        image?.size = NSSize(width: 18, height: 18)
        return image
    }
}
