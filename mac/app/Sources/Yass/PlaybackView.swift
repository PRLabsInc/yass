import SwiftUI

struct PlaybackView: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        if let err = model.playbackError {
            Text(err).font(.system(size: 13)).foregroundStyle(Theme.text2).padding(.top, 18)
        } else if let pb = model.playback {
            let steps = pb.steps ?? []
            if steps.isEmpty {
                Text(pb.recording == false ? "Recording is turned off on this server, so nothing is kept for playback." : "Nothing has run in this sandbox since recording began.").font(.system(size: 13)).foregroundStyle(Theme.text2).padding(.top, 18)
            } else {
                VStack(alignment: .leading, spacing: 0) {
                    summary(pb)
                    Scrubber(steps: steps)
                    RunTimeline(steps: steps)
                    Hairline()
                    HStack(alignment: .top, spacing: 0) {
                        ScrollView { index(pb, steps) }.frame(width: 300)
                        Rectangle().fill(Theme.line).frame(width: 1)
                        ScrollView { detail(pb, steps).padding(.leading, 22) }.frame(maxWidth: .infinity, alignment: .topLeading)
                    }
                }
            }
        } else {
            Text("Reading the record").font(.system(size: 13)).foregroundStyle(Theme.text2).padding(.top, 18)
        }
    }

    private var stopped: Bool {
        model.sandboxes.first(where: { $0.id == model.selected })?.status == "stopped"
    }

    private func summary(_ pb: Playback) -> some View {
        let failed = pb.summary.failedSteps ?? 0
        return VStack(alignment: .leading, spacing: 4) {
            HStack(spacing: 6) {
                Text(pb.summary.steps == 1 ? "1 step" : "\(pb.summary.steps) steps").foregroundStyle(Theme.text)
                Text(failed == 0 ? "none failed" : "\(failed) failed").foregroundStyle(failed == 0 ? Theme.text2 : Theme.bad)
                Text((pb.summary.filesChanged ?? 0) == 1 ? "1 file changed" : "\(pb.summary.filesChanged ?? 0) files changed").foregroundStyle(Theme.text2)
            }
            .font(.system(size: 13, weight: .medium))
            if pb.recording == false {
                Text("Recording is turned off on this server. This is what was kept before.").font(.system(size: 12)).foregroundStyle(Theme.accent)
            }
            if stopped {
                Text("This sandbox is stopped. Resume it to read file history; steps are shown from the server's record.").font(.system(size: 12)).foregroundStyle(Theme.accent)
            } else if pb.fileStates == false {
                Text("File history is off: " + (pb.fileStatesReason ?? "not available in this sandbox")).font(.system(size: 12)).foregroundStyle(Theme.accent)
            }
            if let gaps = pb.summary.notRecorded, !gaps.isEmpty {
                Text("Not recorded: " + gaps.joined(separator: ", "))
                    .font(.system(size: 12)).foregroundStyle(Theme.text3)
            }
        }
        .padding(.top, 14).padding(.bottom, 10)
    }

    private func index(_ pb: Playback, _ steps: [PlaybackStep]) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            SectionTitle(text: "Changed files").padding(.top, -8)
            if (pb.files ?? []).isEmpty {
                Text("No file changed.").font(.system(size: 12)).foregroundStyle(Theme.text3)
            }
            ForEach(pb.files ?? []) { f in
                Button { model.pick(file: f.path) } label: {
                    HStack(spacing: 8) {
                        Rectangle().fill(model.playbackFile == f.path ? Theme.accent : .clear).frame(width: 2, height: 14)
                        Text(f.path).font(Theme.mono(12)).lineLimit(1).truncationMode(.head)
                            .foregroundStyle(model.playbackFile == f.path ? Theme.text : Theme.text2)
                        Spacer(minLength: 4)
                        Text("+\(f.added ?? 0)").font(Theme.mono(11)).foregroundStyle(Theme.ok)
                        Text("-\(f.removed ?? 0)").font(Theme.mono(11)).foregroundStyle(Theme.bad)
                    }
                    .padding(.vertical, 5).padding(.trailing, 14).contentShape(Rectangle())
                }
                .buttonStyle(.plain)
            }
            SectionTitle(text: "Timeline")
            ForEach(steps) { s in
                Button { model.pick(step: s.seq) } label: {
                    HStack(alignment: .firstTextBaseline, spacing: 8) {
                        Text("\(s.seq)").font(Theme.mono(11)).foregroundStyle(Theme.text3).frame(width: 22, alignment: .trailing)
                        Dot(status: s.status == "ok" ? "ok" : "fail")
                        VStack(alignment: .leading, spacing: 2) {
                            Text(s.command).font(Theme.mono(12)).lineLimit(1).foregroundStyle(model.playbackStep == s.seq ? Theme.text : Theme.text2)
                            Text(caption(s)).font(.system(size: 11)).foregroundStyle(Theme.text3)
                        }
                        Spacer(minLength: 0)
                    }
                    .padding(.vertical, 5).padding(.leading, 10).padding(.trailing, 14).contentShape(Rectangle())
                    .overlay(alignment: .leading) {
                        Rectangle().fill(model.playbackStep == s.seq ? Theme.accent : .clear).frame(width: 2).padding(.vertical, 5)
                    }
                }
                .buttonStyle(.plain)
            }
        }
        .padding(.bottom, 24)
    }

    private func caption(_ s: PlaybackStep) -> String {
        var parts: [String] = []
        switch s.status {
        case "ok": parts.append("exit 0")
        case "failed": parts.append("exit \(s.exitCode ?? 1)")
        case "cut": parts.append("cut off before it finished")
        default: parts.append(s.status)
        }
        if let ms = s.durationMs { parts.append(ms < 1000 ? "\(ms) ms" : String(format: "%.1f s", Double(ms) / 1000)) }
        if !s.files.isEmpty { parts.append(s.files.count == 1 ? "1 file" : "\(s.files.count) files") }
        if !s.outsideFiles.isEmpty { parts.append("files changed outside a step before it") }
        return parts.joined(separator: ", ")
    }

    @ViewBuilder private func detail(_ pb: Playback, _ steps: [PlaybackStep]) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            if let seq = model.playbackStep, let s = steps.first(where: { $0.seq == seq }) {
                StepCard(step: s, full: model.playbackFile == nil)
                let states = (s.checkpoints ?? []).filter { $0.kind != "outside" }
                if states.count > 1 {
                    VStack(alignment: .leading, spacing: 0) {
                        Text("File states saved during this step").font(.system(size: 12)).foregroundStyle(Theme.text3).padding(.top, 10).padding(.bottom, 4)
                        ForEach(states) { c in
                            let on = (model.playbackCheckpoint ?? states.last?.id) == c.id
                            Button { model.pick(step: s.seq, checkpoint: c.id) } label: {
                                HStack(spacing: 8) {
                                    Rectangle().fill(on ? Theme.accent : .clear).frame(width: 2, height: 14)
                                    Text(stateLabel(c, s)).font(Theme.mono(12)).foregroundStyle(on ? Theme.text : Theme.text2)
                                    Text((c.files ?? []).map(\.path).joined(separator: ", ")).font(Theme.mono(11)).foregroundStyle(Theme.text3).lineLimit(1)
                                    Spacer(minLength: 0)
                                }
                                .padding(.vertical, 3).contentShape(Rectangle())
                            }
                            .buttonStyle(.plain)
                        }
                    }
                    .padding(.bottom, 8)
                    .overlay(alignment: .bottom) { Hairline() }
                }
            }
            if let file = model.playbackFile {
                HStack(alignment: .firstTextBaseline) {
                    Text(file).font(Theme.mono(13)).foregroundStyle(Theme.text).textSelection(.enabled)
                    Spacer()
                    if model.playbackStep != nil {
                        Button(model.playbackAsOf ? "Show latest" : (model.playbackCheckpoint == nil ? "Rewind file to this step" : "Rewind file to this point")) { model.setAsOf(!model.playbackAsOf) }.buttonStyle(GhostPill())
                    }
                    Button("Close file") { model.pick(file: nil) }.buttonStyle(GhostPill())
                }
                .padding(.top, 14).padding(.bottom, 8)
                if let b = model.blame {
                    if b.lines.isEmpty {
                        Text(model.blameNote ?? "No line history for this file at this point.").font(.system(size: 12)).foregroundStyle(Theme.text3)
                    }
                    LazyVStack(alignment: .leading, spacing: 0) {
                        ForEach(Array(b.lines.enumerated()), id: \.element.id) { i, l in
                            let mine = l.step != nil && l.step == model.playbackStep
                            let written = l.kind != "baseline" && (l.kind == "outside" || (l.step ?? 0) > 0)
                            Button { if let st = l.step, st > 0 { model.pick(step: st, checkpoint: l.kind == "during" ? l.checkpoint : nil) } } label: {
                                HStack(alignment: .firstTextBaseline, spacing: 0) {
                                    Rectangle().fill(mine ? Theme.accent : (written ? Theme.ok : .clear)).frame(width: 2, height: 17)
                                    Text(origin(l)).font(Theme.mono(11)).foregroundStyle(mine ? Theme.accent : (written ? Theme.ok : Theme.text3))
                                        .frame(width: 66, alignment: .leading).padding(.leading, 6)
                                    Text("\(l.line)").font(Theme.mono(11)).foregroundStyle(Theme.text3).frame(width: 34, alignment: .trailing).padding(.trailing, 10)
                                    code(l, i < model.blameSpans.count ? model.blameSpans[i] : nil).font(Theme.mono(12)).lineLimit(1)
                                    Spacer(minLength: 0)
                                }
                                .background(mine ? Theme.tint : .clear)
                                .contentShape(Rectangle())
                            }
                            .buttonStyle(.plain)
                        }
                    }
                } else {
                    Text("Reading line history").font(.system(size: 12)).foregroundStyle(Theme.text3)
                }
            } else if model.playbackStep == nil {
                Text("Pick a file or a step")
                    .font(.system(size: 13)).foregroundStyle(Theme.text2).padding(.top, 18)
            } else if let d = model.stepDiff {
                SectionTitle(text: "What this step changed")
                DiffText(diff: d.diff)
                if d.truncated == true { Text("The rest of this change is too long to show.").font(.system(size: 12)).foregroundStyle(Theme.text3) }
            }
        }
        .padding(.bottom, 24)
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func code(_ l: BlameLine, _ spans: [CodeSpan]?) -> Text {
        guard let spans, !spans.isEmpty, !l.text.isEmpty else { return Text(l.text.isEmpty ? " " : l.text).foregroundStyle(Theme.text) }
        return spans.reduce(Text("")) { $0 + Text($1.t).foregroundStyle(Theme.code($1.k)) }
    }

    private func origin(_ l: BlameLine) -> String {
        if l.kind == "outside" { return "outside" }
        if l.kind == "baseline" { return "before" }
        if let s = l.step, s > 0 { return "step \(s)" }
        return "before"
    }

    private func stateLabel(_ c: PlaybackCheckpoint, _ s: PlaybackStep) -> String {
        if c.kind == "during", let at = c.at, let t = parseTime(at), let start = s.startedAt.flatMap(parseTime) {
            return String(format: "%.0f s in", t.timeIntervalSince(start))
        }
        return c.kind == "during" ? "while running" : "at the end"
    }
}

struct Scrubber: View {
    @Environment(AppModel.self) private var model
    let steps: [PlaybackStep]

    var body: some View {
        HStack(spacing: 10) {
            Button { move(-1) } label: { Image(systemName: "chevron.left").font(.system(size: 11, weight: .medium)) }.buttonStyle(.plain)
            HStack(spacing: 2) {
                ForEach(steps) { s in
                    let on = model.playbackStep == s.seq
                    Button { model.pick(step: s.seq) } label: {
                        RoundedRectangle(cornerRadius: 2)
                            .fill(s.status == "ok" ? (on ? Theme.text : Theme.text3.opacity(0.45)) : Theme.bad.opacity(on ? 1 : 0.65))
                            .frame(maxWidth: 26, minHeight: on ? 22 : 12, maxHeight: on ? 22 : 12)
                            .frame(height: 24)
                            .contentShape(Rectangle())
                    }
                    .buttonStyle(.plain)
                    .help("Step \(s.seq): \(s.command)")
                }
            }
            Button { move(1) } label: { Image(systemName: "chevron.right").font(.system(size: 11, weight: .medium)) }.buttonStyle(.plain)
            Text(model.playbackStep.map { "Step \($0) of \(steps.count)" } ?? (steps.count == 1 ? "1 step" : "\(steps.count) steps")).font(Theme.mono(12)).foregroundStyle(Theme.text2)
            Spacer()
        }
        .foregroundStyle(Theme.text2)
        .padding(.bottom, 12)
    }

    private func move(_ by: Int) {
        guard let first = steps.first?.seq, let last = steps.last?.seq else { return }
        let next = (model.playbackStep ?? (by > 0 ? first - 1 : last + 1)) + by
        if next >= first, next <= last { model.pick(step: next) }
    }
}

struct StepCard: View {
    let step: PlaybackStep
    let full: Bool

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                Dot(status: step.status == "ok" ? "ok" : "fail")
                Text("Step \(step.seq)").font(.system(size: 13, weight: .semibold))
                Text(verdict).font(Theme.mono(12)).foregroundStyle(step.status == "ok" ? Theme.text2 : Theme.bad)
                if let at = step.startedAt { Text(ago(at)).font(.system(size: 12)).foregroundStyle(Theme.text3) }
            }
            Text(step.command).font(Theme.mono(12)).foregroundStyle(Theme.text).textSelection(.enabled).lineLimit(full ? nil : 3)
            let out = tail((step.stdout ?? "") + (step.stderr ?? ""), full ? 400 : 8)
            if !out.isEmpty {
                Text(out).font(Theme.mono(12)).foregroundStyle(Theme.text2).textSelection(.enabled).padding(.top, 2)
            }
            if step.truncated == true { Text("Output was longer than what is kept.").font(.system(size: 11)).foregroundStyle(Theme.text3) }
            if !step.outsideFiles.isEmpty {
                Text("Changed outside a recorded step before this one: " + step.outsideFiles.map(\.path).joined(separator: ", "))
                    .font(.system(size: 12)).foregroundStyle(Theme.accent)
            }
        }
        .padding(.top, 14).padding(.bottom, 12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .overlay(alignment: .bottom) { Hairline() }
    }

    private var verdict: String {
        switch step.status {
        case "ok": return "exit 0"
        case "failed": return "exit \(step.exitCode ?? 1)"
        case "cut": return "cut off before it finished"
        default: return step.status
        }
    }

    private func tail(_ s: String, _ n: Int) -> String {
        let lines = s.trimmingCharacters(in: .newlines).split(separator: "\n", omittingEmptySubsequences: false)
        return lines.suffix(n).joined(separator: "\n")
    }
}

struct DiffText: View {
    let diff: String
    var body: some View {
        LazyVStack(alignment: .leading, spacing: 0) {
            ForEach(Array(diff.split(separator: "\n", omittingEmptySubsequences: false).enumerated()), id: \.offset) { _, line in
                Text(line.isEmpty ? " " : String(line)).font(Theme.mono(12)).foregroundStyle(color(line)).lineLimit(1)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(tint(line))
            }
        }
        .textSelection(.enabled)
    }

    private func tint(_ l: Substring) -> Color {
        if l.hasPrefix("+++") || l.hasPrefix("---") { return .clear }
        if l.hasPrefix("+") { return Theme.added }
        if l.hasPrefix("-") { return Theme.removed }
        return .clear
    }

    private func color(_ l: Substring) -> Color {
        if l.hasPrefix("+++") || l.hasPrefix("---") || l.hasPrefix("diff ") || l.hasPrefix("index ") { return Theme.text3 }
        if l.hasPrefix("@@") { return Theme.text3 }
        if l.hasPrefix("+") { return Theme.ok }
        if l.hasPrefix("-") { return Theme.bad }
        return Theme.text2
    }
}
