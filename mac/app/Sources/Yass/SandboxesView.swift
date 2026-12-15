import SwiftUI

struct SandboxesView: View {
    @Environment(AppModel.self) private var model
    @State private var creating = false

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            PageHeader(title: "Sandboxes", subtitle: subtitle) {
                Button("New sandbox") { creating = true }.buttonStyle(PrimaryPill()).disabled(!model.connected)
            }
            if let err = model.listError {
                Hairline()
                HStack(spacing: 8) { Dot(status: "fail"); Text("Could not read the sandboxes: " + err).font(.system(size: 14)) }.padding(.top, 18)
                Spacer()
            } else if model.sandboxes.isEmpty {
                Hairline()
                Text(model.connected ? "No sandboxes on this server yet." : (model.connectionError ?? "Connecting to the server."))
                    .font(.system(size: 14)).foregroundStyle(Theme.text2).padding(.top, 18)
                Spacer()
            } else {
                header
                Hairline()
                ScrollView {
                    LazyVStack(spacing: 0) {
                        ForEach(model.sandboxes) { sb in
                            Button { model.open(sb) } label: { row(sb) }.buttonStyle(.plain)
                            Hairline()
                        }
                    }
                }
            }
        }
        .sheet(isPresented: $creating) { NewSandboxSheet() }
    }

    private var subtitle: String {
        let running = model.sandboxes.filter(\.isRunning).count
        return "\(running) running, \(model.sandboxes.count) on \(model.host?.hostname ?? model.server ?? "")"
    }

    private var header: some View {
        HStack(spacing: 0) {
            Text("Name").frame(maxWidth: .infinity, alignment: .leading)
            Text("Runs on").frame(width: 150, alignment: .leading)
            Text("Internet").frame(width: 80, alignment: .leading)
            Text("Runtime").frame(width: 90, alignment: .leading)
            Text("CPU").frame(width: 70, alignment: .trailing)
            Text("Memory").frame(width: 130, alignment: .trailing)
            Text("Created").frame(width: 100, alignment: .trailing)
            Spacer().frame(width: 24)
        }
        .font(.system(size: 12)).foregroundStyle(Theme.text3).padding(.bottom, 8)
    }

    private func row(_ sb: Sandbox) -> some View {
        let st = sb.isRunning ? model.stats[sb.id] : nil
        return HStack(spacing: 0) {
            HStack(spacing: 10) {
                Group { if sb.isRunning { PulseDot() } else { Dot(status: sb.status).help(sb.status) } }.padding(.leading, 7)
                Text(sb.name).font(.system(size: 14, weight: .medium))
                if sb.browser == true { Text("browser").font(Theme.mono(11)).foregroundStyle(Theme.text3) }
                if !sb.isRunning, sb.status != "stopped" { Text(sb.status).font(Theme.mono(11)).foregroundStyle(Theme.text3) }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            ProviderBadge(host: model.host).frame(width: 150, alignment: .leading)
            Text(sb.networkPolicy == "deny" ? "Blocked" : "Open").font(.system(size: 12)).foregroundStyle(sb.networkPolicy == "deny" ? Theme.accent : Theme.text2).frame(width: 80, alignment: .leading)
            Text(sb.runtime).font(Theme.mono(12)).foregroundStyle(Theme.text2).frame(width: 90, alignment: .leading)
            Text(st.map { String(format: "%.1f%%", $0.cpuPercent) } ?? "").font(Theme.mono(12)).frame(width: 70, alignment: .trailing)
            Text(st.map { String(format: "%.0f / %.0f MB", $0.memoryUsageMb, $0.memoryLimitMb) } ?? "").font(Theme.mono(12)).frame(width: 130, alignment: .trailing)
            Text(ago(sb.createdAt)).font(.system(size: 12)).foregroundStyle(Theme.text2).frame(width: 100, alignment: .trailing)
            Image(systemName: "chevron.right").font(.system(size: 10)).foregroundStyle(Theme.text3).frame(width: 24, alignment: .trailing)
        }
        .padding(.vertical, 12)
        .contentShape(Rectangle())
    }
}

struct NewSandboxSheet: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var name = ""
    @State private var browser = false
    @State private var noInternet = false

    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            Text("New sandbox").font(Theme.display(24))
            TextField("Name (optional)", text: $name).textFieldStyle(.roundedBorder)
            Toggle("Browser and desktop", isOn: $browser)
            Toggle("No internet", isOn: $noInternet)
            HStack {
                Spacer()
                Button("Cancel") { dismiss() }.buttonStyle(GhostPill())
                Button(model.busy.contains("new") ? "Creating" : "Create") {
                    Task {
                        await model.create(name: name.trimmingCharacters(in: .whitespaces), browser: browser, noInternet: noInternet)
                        if model.notice == nil { dismiss() }
                    }
                }
                .buttonStyle(PrimaryPill()).disabled(model.busy.contains("new"))
            }
            if let n = model.notice { Text(n).font(.system(size: 12)).foregroundStyle(Theme.bad) }
        }
        .padding(26).frame(width: 380).background(Theme.bg)
    }
}
