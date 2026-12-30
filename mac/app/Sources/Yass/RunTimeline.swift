import SwiftUI

struct RunTimeline: View {
    @Environment(AppModel.self) private var model
    let steps: [PlaybackStep]

    private let gap: CGFloat = 92

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            ScrollView(.horizontal, showsIndicators: false) {
                ZStack(alignment: .topLeading) {
                    Rectangle().fill(Theme.ghostLine).frame(width: gap * CGFloat(max(steps.count - 1, 0)), height: 2).offset(x: gap / 2, y: 33)
                    if let at = reached {
                        Rectangle().fill(Theme.text).frame(width: gap * CGFloat(at), height: 2).offset(x: gap / 2, y: 33)
                    }
                    HStack(alignment: .top, spacing: 0) {
                        ForEach(Array(steps.enumerated()), id: \.element.seq) { i, s in
                            Button { model.pick(step: s.seq) } label: { node(s, first: i == 0, last: i == steps.count - 1) }
                                .buttonStyle(.plain)
                                .help("Step \(s.seq): \(s.command)")
                        }
                    }
                }
                .padding(.vertical, 2)
            }
            HStack(spacing: 16) {
                key(Circle().fill(Theme.ok).frame(width: 8, height: 8), "Worked")
                key(Circle().fill(Theme.bad).frame(width: 8, height: 8), "Failed")
                key(Circle().strokeBorder(Theme.accent, lineWidth: 2).frame(width: 12, height: 12), "Files saved, can rewind here")
            }
        }
        .padding(.bottom, 12)
    }

    private var reached: Int? {
        guard let seq = model.playbackStep else { return nil }
        return steps.firstIndex(where: { $0.seq == seq })
    }

    private func node(_ s: PlaybackStep, first: Bool, last: Bool) -> some View {
        let on = model.playbackStep == s.seq
        let failed = s.status != "ok"
        let saved = !s.files.isEmpty
        return VStack(spacing: 0) {
            Text(headline(s, first: first, last: last))
                .font(.system(size: 11, weight: .medium))
                .foregroundStyle(failed ? Theme.bad : Theme.text)
                .lineLimit(1)
                .frame(height: 16)
            ZStack {
                Circle().fill(Theme.bg).frame(width: 26, height: 26)
                if on { Circle().strokeBorder(Theme.text, lineWidth: 1.5).frame(width: 26, height: 26) }
                if saved { Circle().strokeBorder(Theme.accent, lineWidth: 2.5).frame(width: 18, height: 18) }
                Circle().fill(failed ? Theme.bad : Theme.ok).frame(width: saved ? 7 : (failed ? 14 : 10), height: saved ? 7 : (failed ? 14 : 10))
            }
            .frame(height: 36)
            Text(caption(s))
                .font(.system(size: 11))
                .foregroundStyle(on ? Theme.text : Theme.text2)
                .lineLimit(1)
                .truncationMode(.middle)
                .frame(height: 16)
        }
        .frame(width: gap)
        .contentShape(Rectangle())
    }

    private func headline(_ s: PlaybackStep, first: Bool, last: Bool) -> String {
        if s.status == "cut" { return "Cut off" }
        if s.status != "ok" { return "Failed" }
        if first { return "Start" }
        if last { return "End" }
        return " "
    }

    private func caption(_ s: PlaybackStep) -> String {
        if s.status != "ok", s.status != "cut" { return "exit \(s.exitCode ?? 1)" }
        let files = s.files
        if files.count == 1, let f = files.first { return "changed " + (f.path.split(separator: "/").last.map(String.init) ?? f.path) }
        if files.count > 1 { return "changed \(files.count) files" }
        return "ran " + program(s.command)
    }

    private func program(_ command: String) -> String {
        let last = command.components(separatedBy: "&&").last ?? command
        let word = last.trimmingCharacters(in: .whitespaces).split(separator: " ").first.map(String.init) ?? command
        return word.split(separator: "/").last.map(String.init) ?? word
    }

    private func key(_ mark: some View, _ text: String) -> some View {
        HStack(spacing: 6) {
            mark
            Text(text).font(.system(size: 11)).foregroundStyle(Theme.text2)
        }
    }
}
