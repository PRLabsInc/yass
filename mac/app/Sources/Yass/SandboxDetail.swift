import AppKit
import Charts
import SwiftUI
import WebKit

struct SandboxDetail: View {
    @Environment(AppModel.self) private var model
    @State private var confirmDelete = false
    @State private var forking = false
    @State private var forkName = ""

    private var sandbox: Sandbox? { model.sandboxes.first { $0.id == model.selected } }

    var body: some View {
        if let sb = sandbox {
            VStack(alignment: .leading, spacing: 0) {
                Button { model.closeDetail() } label: {
                    HStack(spacing: 4) { Image(systemName: "chevron.left").font(.system(size: 10)); Text("Sandboxes") }
                        .font(.system(size: 12)).foregroundStyle(Theme.text2)
                }
                .buttonStyle(.plain).padding(.bottom, 8)
                PageHeader(title: sb.name, subtitle: "\(sb.status) on \(sb.runtime), \(sb.vcpus) vCPU, \(sb.memoryMb) MB") {
                    HStack(spacing: 8) {
                        if sb.isRunning {
                            Button("Stop") { Task { await model.stop(sb.id) } }.buttonStyle(GhostPill())
                        } else {
                            Button("Resume") { Task { await model.resume(sb.id) } }.buttonStyle(PrimaryPill())
                        }
                        Button("Fork") { forkName = sb.name + "-fork"; forking = true }.buttonStyle(GhostPill())
                        Button("Delete") { confirmDelete = true }.buttonStyle(GhostPill(tint: Theme.bad))
                    }
                    .disabled(model.busy.contains(sb.id))
                }
                if model.tab != .playback {
                    HStack(spacing: 28) {
                        MetricChart(title: "CPU", unit: "%", samples: model.history[sb.id] ?? [], value: \.cpu)
                        MetricChart(title: "Memory", unit: " MB", samples: model.history[sb.id] ?? [], value: \.memory)
                    }
                    .frame(height: 150)
                }
                tabs(sb)
                Hairline()
                Group {
                    switch model.tab {
                    case .overview: Overview(sandbox: sb)
                    case .logs: Logs()
                    case .playback: PlaybackView()
                    case .desktop: Desktop()
                    }
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            }
            .confirmationDialog("Delete \(sb.name)?", isPresented: $confirmDelete) {
                Button("Delete", role: .destructive) { Task { await model.delete(sb.id) } }
            } message: { Text("The sandbox and everything in it is removed. This cannot be undone.") }
            .sheet(isPresented: $forking) {
                VStack(alignment: .leading, spacing: 16) {
                    Text("Fork \(sb.name)").font(Theme.display(24))
                    TextField("Name", text: $forkName).textFieldStyle(.roundedBorder)
                    HStack {
                        Spacer()
                        Button("Cancel") { forking = false }.buttonStyle(GhostPill())
                        Button("Fork") {
                            forking = false
                            Task { await model.fork(sb.id, name: forkName) }
                        }
                        .buttonStyle(PrimaryPill()).disabled(forkName.isEmpty)
                    }
                }
                .padding(26).frame(width: 380).background(Theme.bg)
            }
        }
    }

    private func tabs(_ sb: Sandbox) -> some View {
        HStack {
            Segments(items: DetailTab.allCases.filter { $0 != .desktop || sb.browser == true }, selected: model.tab, title: { $0.rawValue }) { model.show($0) }
            Spacer()
        }
        .padding(.top, 18).padding(.bottom, 6)
    }
}

struct MetricChart: View {
    let title: String
    let unit: String
    let samples: [Sample]
    let value: KeyPath<Sample, Double>
    @State private var hover: Date?

    private var picked: Sample? {
        guard let hover else { return nil }
        return samples.min { abs($0.time.timeIntervalSince(hover)) < abs($1.time.timeIntervalSince(hover)) }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                Text(title).font(.system(size: 12)).foregroundStyle(Theme.text3)
                if let s = picked ?? samples.last {
                    Text(String(format: "%.1f", s[keyPath: value]) + unit).font(Theme.mono(15)).foregroundStyle(Theme.text)
                    if picked != nil { Text(s.time, style: .time).font(.system(size: 11)).foregroundStyle(Theme.text3) }
                }
            }
            if samples.count < 2 {
                Text("Waiting for live data").font(.system(size: 12)).foregroundStyle(Theme.text3)
                    .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .leading)
            } else {
                Chart {
                    ForEach(samples) { s in
                        LineMark(x: .value("Time", s.time), y: .value(title, s[keyPath: value]))
                            .lineStyle(StrokeStyle(lineWidth: 2, lineCap: .round, lineJoin: .round))
                            .foregroundStyle(Theme.accent)
                    }
                    if let last = samples.last {
                        PointMark(x: .value("Time", last.time), y: .value(title, last[keyPath: value]))
                            .symbolSize(46).foregroundStyle(Theme.accent)
                    }
                    if let p = picked {
                        RuleMark(x: .value("Time", p.time)).lineStyle(StrokeStyle(lineWidth: 1)).foregroundStyle(Theme.text3)
                    }
                }
                .chartYScale(domain: .automatic(includesZero: true))
                .chartXAxis(.hidden)
                .chartYAxis {
                    AxisMarks(position: .leading, values: .automatic(desiredCount: 3)) { _ in
                        AxisGridLine().foregroundStyle(Theme.line)
                        AxisValueLabel().font(Theme.mono(10)).foregroundStyle(Theme.text3)
                    }
                }
                .chartOverlay { proxy in
                    GeometryReader { geo in
                        Rectangle().fill(.clear).contentShape(Rectangle())
                            .onContinuousHover { phase in
                                switch phase {
                                case .active(let p):
                                    if let frame = proxy.plotFrame { hover = proxy.value(atX: p.x - geo[frame].origin.x) }
                                case .ended: hover = nil
                                }
                            }
                    }
                }
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
    }
}

struct Overview: View {
    @Environment(AppModel.self) private var model
    let sandbox: Sandbox

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                HStack(alignment: .top) {
                    Fact(label: "Address", value: model.inspect?.ip ?? "")
                    Fact(label: "Network", value: sandbox.networkPolicy == "deny" ? "no internet" : (model.inspect?.network ?? ""))
                    Fact(label: "Image", value: sandbox.image)
                    Fact(label: "Created", value: ago(sandbox.createdAt))
                }
                .padding(.top, 18)
                SectionTitle(text: "Ports")
                let ports = model.inspect?.listeningPorts ?? []
                if ports.isEmpty {
                    Text(sandbox.isRunning ? "Nothing is listening inside this sandbox." : "The sandbox is not running.")
                        .font(.system(size: 13)).foregroundStyle(Theme.text2)
                }
                ForEach(ports, id: \.self) { port in
                    HStack {
                        Text(String(port)).font(Theme.mono(13)).frame(width: 70, alignment: .leading)
                        if let local = model.forwards["\(sandbox.id):\(port)"] {
                            Text("127.0.0.1:" + String(local)).font(Theme.mono(13)).foregroundStyle(Theme.text2).textSelection(.enabled)
                            Spacer()
                            Button("Open") { NSWorkspace.shared.open(URL(string: "http://127.0.0.1:\(local)")!) }.buttonStyle(GhostPill())
                        } else {
                            Spacer()
                            Button("Forward to this Mac") { Task { await model.forward(sandbox: sandbox.id, port: port) } }.buttonStyle(GhostPill())
                        }
                    }
                    .padding(.vertical, 6)
                    Hairline()
                }
                SectionTitle(text: "Processes")
                ForEach(model.inspect?.processes ?? [], id: \.self) { p in
                    HStack(spacing: 0) {
                        Text(String(p.pid)).frame(width: 60, alignment: .leading)
                        Text(p.user).frame(width: 70, alignment: .leading)
                        Text(p.cpu + "%").frame(width: 60, alignment: .trailing)
                        Text(p.mem + "%").frame(width: 60, alignment: .trailing)
                        Text(p.command).lineLimit(1).truncationMode(.middle).padding(.leading, 16).frame(maxWidth: .infinity, alignment: .leading)
                    }
                    .font(Theme.mono(12)).foregroundStyle(Theme.text2).padding(.vertical, 5)
                }
            }
            .padding(.bottom, 24)
        }
    }
}

struct Logs: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                let sources = model.logs.keys.sorted()
                if sources.isEmpty {
                    Text("No logs from this sandbox yet.").font(.system(size: 13)).foregroundStyle(Theme.text2).padding(.top, 18)
                }
                ForEach(sources, id: \.self) { key in
                    SectionTitle(text: key)
                    Text(model.logs[key] ?? "").font(Theme.mono(12)).foregroundStyle(Theme.text2)
                        .textSelection(.enabled).frame(maxWidth: .infinity, alignment: .leading)
                }
            }
            .padding(.bottom, 24)
        }
    }
}

struct Desktop: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        if let port = model.desktopPort {
            WebView(url: URL(string: "http://127.0.0.1:\(port)/vnc.html?autoconnect=true&resize=scale")!)
                .padding(.vertical, 14)
        } else {
            Text("Opening the desktop").font(.system(size: 13)).foregroundStyle(Theme.text2).padding(.top, 18)
        }
    }
}

struct WebView: NSViewRepresentable {
    let url: URL
    func makeNSView(context: Context) -> WKWebView {
        let v = WKWebView()
        v.load(URLRequest(url: url))
        return v
    }
    func updateNSView(_ v: WKWebView, context: Context) {
        if v.url?.port != url.port { v.load(URLRequest(url: url)) }
    }
}
