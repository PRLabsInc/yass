import SwiftUI

struct RunPlan {
    let xs: [CGFloat]
    let ends: [CGFloat]
    let width: CGFloat
    let total: Double
    private let anchors: [(t: Double, x: CGFloat)]

    init(steps: [PlaybackStep], width: CGFloat, minGap: CGFloat) {
        let starts = steps.map { $0.startedAt.flatMap(parseTime) }
        let origin = starts.compactMap { $0 }.first
        var secs: [Double] = []
        var last = 0.0
        for (i, s) in starts.enumerated() {
            var t = last + (i == 0 ? 0 : 1)
            if let s, let origin { t = max(s.timeIntervalSince(origin), last) }
            secs.append(t)
            last = t
        }
        let tail = Double(steps.last?.durationMs ?? 0) / 1000
        let total = max((secs.last ?? 0) + tail, 1)
        let scale = width / CGFloat(total)
        var xs: [CGFloat] = []
        for (i, t) in secs.enumerated() {
            let want = CGFloat(t) * scale
            xs.append(i == 0 ? want : max(want, xs[i - 1] + minGap))
        }
        let end = max(CGFloat(total) * scale, (xs.last ?? 0) + minGap)
        var anchors: [(t: Double, x: CGFloat)] = []
        for (t, x) in zip(secs, xs) { anchors.append((t, x)) }
        anchors.append((total, end))
        self.anchors = anchors
        self.xs = xs
        self.width = end
        self.total = total
        var ends: [CGFloat] = []
        for (i, s) in steps.enumerated() {
            let limit = (i + 1 < xs.count ? xs[i + 1] : end) - 5
            let want = RunPlan.place(secs[i] + Double(s.durationMs ?? 0) / 1000, anchors)
            ends.append(max(xs[i], min(want, limit)))
        }
        self.ends = ends
    }

    func x(_ t: Double) -> CGFloat { RunPlan.place(t, anchors) }

    private static func place(_ t: Double, _ anchors: [(t: Double, x: CGFloat)]) -> CGFloat {
        guard let first = anchors.first, let last = anchors.last else { return 0 }
        if t <= first.t { return first.x }
        if t >= last.t { return last.x }
        for i in 1..<anchors.count where t <= anchors[i].t {
            let a = anchors[i - 1], b = anchors[i]
            if b.t <= a.t { return b.x }
            return a.x + (b.x - a.x) * CGFloat((t - a.t) / (b.t - a.t))
        }
        return last.x
    }

    var ticks: [(label: String, x: CGFloat)] {
        let every = [5.0, 15, 30, 60, 120, 300, 600, 1800, 3600, 7200].first { total / $0 <= 9 } ?? 14400
        var out: [(label: String, x: CGFloat)] = []
        var t = 0.0
        while t <= total {
            let at = x(t)
            if out.last.map({ at - $0.x >= 40 }) ?? true {
                let whole = Int(t)
                out.append((whole >= 3600 ? String(format: "%d:%02d:%02d", whole / 3600, whole % 3600 / 60, whole % 60) : String(format: "%d:%02d", whole / 60, whole % 60), at))
            }
            t += every
        }
        return out
    }
}

struct RunTimeline: View {
    @Environment(AppModel.self) private var model
    let steps: [PlaybackStep]
    let notRun: [PlaybackProposal]
    let forks: [PlaybackFork]

    private let lead: CGFloat = 92
    private let runY: CGFloat = 46
    private let rowGap: CGFloat = 17

    private var proposal: String? { model.playbackProposal }

    private var rows: [Int] {
        var last: [Int] = []
        var out: [Int] = []
        for p in notRun {
            let at = steps.lastIndex(where: { $0.seq <= p.afterStep }) ?? 0
            if let free = last.firstIndex(where: { at - $0 >= 6 }) {
                last[free] = at
                out.append(free)
            } else {
                last.append(at)
                out.append(last.count - 1)
            }
        }
        return out
    }

    private var proposalRows: Int { (rows.max() ?? -1) + 1 }
    private var forkTop: CGFloat { runY + 30 + CGFloat(proposalRows) * rowGap + (proposalRows > 0 ? 10 : 0) }
    private var height: CGFloat { forkTop + CGFloat(forks.count) * rowGap + (forks.isEmpty ? 0 : 6) }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            GeometryReader { geo in
                let plan = RunPlan(steps: steps, width: max(geo.size.width - lead - 150, 240), minGap: 13)
                ScrollView(.horizontal, showsIndicators: false) {
                    chart(plan).frame(width: lead + plan.width + 150, height: height, alignment: .topLeading)
                }
            }
            .frame(height: height)
            strip.padding(.top, 8).padding(.bottom, 12)
        }
    }

    private func chart(_ plan: RunPlan) -> some View {
        ZStack(alignment: .topLeading) {
            Canvas { g, _ in draw(&g, plan) }
            laneLabel("Run", runY)
            if !notRun.isEmpty { laneLabel("Did not run", proposalY(0)) }
            if !forks.isEmpty { laneLabel(forks.count == 1 ? "Fork" : "Forks", forkY(0)) }
            ForEach(plan.ticks, id: \.label) { tick in
                Text(tick.label).font(.system(size: 10)).monospacedDigit().foregroundStyle(Theme.text3).fixedSize()
                    .position(x: lead + tick.x, y: 7)
            }
            ForEach(Array(steps.enumerated()), id: \.element.seq) { i, s in
                Button { model.pick(step: s.seq) } label: { Color.clear.contentShape(Rectangle()) }
                    .buttonStyle(.plain)
                    .frame(width: 13, height: 30)
                    .position(x: lead + plan.xs[i], y: runY)
                    .help("Step \(s.seq): \(s.command)")
            }
            ForEach(Array(notRun.enumerated()), id: \.element.id) { i, p in
                Button { model.pick(proposal: p.id) } label: { Color.clear.contentShape(Rectangle()) }
                    .buttonStyle(.plain)
                    .frame(width: 64, height: 15)
                    .position(x: lead + branchX(p.afterStep, plan) + 38, y: proposalY(i))
                    .help(p.command)
            }
            ForEach(Array(forks.enumerated()), id: \.element.sandboxId) { i, f in
                Button { if let sb = model.sandbox(named: f.sandboxId) { model.open(sb) } } label: {
                    HStack(spacing: 6) {
                        Text(f.name).font(.system(size: 11, weight: .medium)).foregroundStyle(Theme.text)
                        Text("from step \(f.step)").font(.system(size: 11)).foregroundStyle(Theme.text3)
                    }
                    .fixedSize().contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .offset(x: lead + branchX(f.step, plan) + 84, y: forkY(i) - 8)
                .help("Open \(f.name)")
            }
        }
    }

    private func laneLabel(_ text: String, _ y: CGFloat) -> some View {
        Text(text).font(.system(size: 11)).foregroundStyle(Theme.text3).fixedSize()
            .frame(width: lead - 14, alignment: .leading)
            .offset(x: 0, y: y - 7)
    }

    private func proposalY(_ i: Int) -> CGFloat { runY + 30 + CGFloat(i < rows.count ? rows[i] : 0) * rowGap }
    private func forkY(_ i: Int) -> CGFloat { forkTop + CGFloat(i) * rowGap }

    private func branchX(_ after: Int, _ plan: RunPlan) -> CGFloat {
        guard let i = steps.lastIndex(where: { $0.seq <= after }) else { return plan.xs.first ?? 0 }
        return plan.xs[i]
    }

    private func draw(_ g: inout GraphicsContext, _ plan: RunPlan) {
        let ink = GraphicsContext.Shading.color(Theme.text)
        let soft = GraphicsContext.Shading.color(Theme.text3)
        let alert = GraphicsContext.Shading.color(Theme.accent)
        let paper = GraphicsContext.Shading.color(Theme.bg)

        var axis = Path()
        axis.move(to: CGPoint(x: lead, y: 18))
        axis.addLine(to: CGPoint(x: lead + plan.width, y: 18))
        g.stroke(axis, with: .color(Theme.line), lineWidth: 1)
        for tick in plan.ticks {
            var p = Path()
            p.move(to: CGPoint(x: lead + tick.x, y: 15))
            p.addLine(to: CGPoint(x: lead + tick.x, y: 18))
            g.stroke(p, with: .color(Theme.ghostLine), lineWidth: 1)
        }

        for (i, p) in notRun.enumerated() {
            let on = proposal == p.id
            let x = lead + branchX(p.afterStep, plan) + 4
            let y = proposalY(i)
            var path = Path()
            path.move(to: CGPoint(x: x, y: runY))
            path.addQuadCurve(to: CGPoint(x: x + 14, y: y), control: CGPoint(x: x, y: y))
            path.addLine(to: CGPoint(x: x + 56, y: y))
            g.stroke(path, with: on ? ink : soft, style: StrokeStyle(lineWidth: on ? 1.6 : 1.2, lineCap: .round, dash: [3, 3.5]))
            var end = Path()
            if p.status == "blocked" {
                end.move(to: CGPoint(x: x + 60, y: y - 3.5)); end.addLine(to: CGPoint(x: x + 67, y: y + 3.5))
                end.move(to: CGPoint(x: x + 67, y: y - 3.5)); end.addLine(to: CGPoint(x: x + 60, y: y + 3.5))
            } else {
                end.move(to: CGPoint(x: x + 60, y: y - 4)); end.addLine(to: CGPoint(x: x + 60, y: y + 4))
            }
            g.stroke(end, with: on ? ink : soft, style: StrokeStyle(lineWidth: on ? 1.6 : 1.3, lineCap: .round))
        }

        for (i, f) in forks.enumerated() {
            let x = lead + branchX(f.step, plan)
            let y = forkY(i)
            var path = Path()
            path.move(to: CGPoint(x: x, y: runY))
            path.addCurve(to: CGPoint(x: x + 26, y: y), control1: CGPoint(x: x + 2, y: y - 4), control2: CGPoint(x: x + 8, y: y))
            path.addLine(to: CGPoint(x: x + 66, y: y))
            g.stroke(path, with: ink, style: StrokeStyle(lineWidth: 1.5, lineCap: .round))
            let ring = Path(ellipseIn: CGRect(x: x + 66, y: y - 4.5, width: 9, height: 9))
            g.fill(ring, with: paper)
            g.stroke(ring, with: ink, lineWidth: 1.5)
        }

        if let first = plan.xs.first {
            var base = Path()
            base.move(to: CGPoint(x: lead + first, y: runY))
            base.addLine(to: CGPoint(x: lead + plan.width, y: runY))
            g.stroke(base, with: ink, style: StrokeStyle(lineWidth: 1.5, lineCap: .round))
        }
        for (i, s) in steps.enumerated() {
            let failed = s.status == "failed" || s.status == "error" || s.status == "cut"
            let shade = failed ? alert : (s.status == "running" ? soft : ink)
            let x = lead + plan.xs[i]
            let to = lead + plan.ends[i]
            if to - x >= 7 {
                var long = Path()
                long.move(to: CGPoint(x: x, y: runY))
                long.addLine(to: CGPoint(x: to, y: runY))
                g.stroke(long, with: shade, style: StrokeStyle(lineWidth: 4, lineCap: .round))
            }
            if model.playbackStep == s.seq {
                g.stroke(Path(ellipseIn: CGRect(x: x - 9, y: runY - 9, width: 18, height: 18)), with: shade, lineWidth: 1.2)
            }
            if (s.checkpoints ?? []).isEmpty {
                g.fill(Path(ellipseIn: CGRect(x: x - 3, y: runY - 3, width: 6, height: 6)), with: shade)
            } else {
                let ring = Path(ellipseIn: CGRect(x: x - 4.5, y: runY - 4.5, width: 9, height: 9))
                g.fill(ring, with: paper)
                g.stroke(ring, with: shade, lineWidth: 1.6)
            }
        }
    }

    @ViewBuilder private var strip: some View {
        if let p = notRun.first(where: { $0.id == proposal }) {
            picked(p.status == "blocked" ? "Blocked after step \(p.afterStep)" : "Proposed after step \(p.afterStep), did not run", p.command, p.afterStep, proposed: true)
        } else if let seq = model.playbackStep, let s = steps.first(where: { $0.seq == seq }) {
            picked("Step \(s.seq)", s.command, s.seq)
        } else {
            HStack(spacing: 14) {
                key(Circle().fill(Theme.text).frame(width: 6, height: 6), "step")
                key(Circle().strokeBorder(Theme.text, lineWidth: 1.6).frame(width: 9, height: 9), "files saved")
                key(Circle().fill(Theme.accent).frame(width: 6, height: 6), "failed")
                if !notRun.isEmpty { key(Rectangle().fill(Theme.text3).frame(width: 12, height: 1.2), "proposed, did not run") }
                Spacer(minLength: 0)
            }
            .frame(height: 34)
        }
    }

    private func picked(_ label: String, _ command: String, _ step: Int, proposed: Bool = false) -> some View {
        let point = savedAt(step)
        return VStack(alignment: .leading, spacing: 6) {
            HStack(spacing: 10) {
                Text(label).font(.system(size: 12)).foregroundStyle(Theme.text3).fixedSize()
                Text(command).font(Theme.mono(12)).foregroundStyle(Theme.text).lineLimit(1).truncationMode(.tail).textSelection(.enabled)
                Spacer(minLength: 8)
                if let point {
                    Button(model.forking ? "Forking" : "Fork from step \(point)") { Task { await model.fork(atStep: point) } }
                        .buttonStyle(PrimaryPill())
                        .disabled(model.forking)
                        .help("Make a separate sandbox with the project files as saved at step \(point)")
                }
            }
            .frame(height: 34)
            if let made = model.forkMade {
                HStack(spacing: 10) {
                    Text("\(made.sandbox.name) is ready with the project files as saved at step \(made.step).").font(.system(size: 12)).foregroundStyle(Theme.text)
                    Button("Open \(made.sandbox.name)") { if let sb = model.sandbox(named: made.sandbox.id) { model.open(sb) } }.buttonStyle(GhostPill())
                }
            } else if let err = model.forkError {
                Text(err).font(.system(size: 12)).foregroundStyle(Theme.accent)
            } else if let point {
                Text("A fork is a separate copy of this sandbox. Its project files go back to how they were saved at step \(point). Installed packages, running programs and ignored files stay as they are now. This sandbox does not change." + (proposed ? " The fork does not run this command: run it there yourself." : ""))
                    .font(.system(size: 12)).foregroundStyle(Theme.text3).fixedSize(horizontal: false, vertical: true)
            } else {
                Text("No files were saved at or before this point, so there is nothing to fork from.").font(.system(size: 12)).foregroundStyle(Theme.text3)
            }
        }
    }

    private func savedAt(_ step: Int) -> Int? {
        steps.last(where: { $0.seq <= step && !($0.checkpoints ?? []).isEmpty })?.seq
    }

    private func key(_ mark: some View, _ text: String) -> some View {
        HStack(spacing: 6) {
            mark
            Text(text).font(.system(size: 11)).foregroundStyle(Theme.text3)
        }
    }
}

struct RunDot: View {
    let status: String
    var body: some View {
        Circle().fill(status == "ok" ? Theme.text : (status == "running" ? Theme.text3 : Theme.accent)).frame(width: 6, height: 6)
    }
}
