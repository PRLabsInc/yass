import SwiftUI

struct RootView: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        VStack(spacing: 0) {
            TopBar().frame(height: 52)
            content.frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        }
        .ignoresSafeArea()
        .background(Theme.bg)
        .foregroundStyle(Theme.text)
    }

    @ViewBuilder private var content: some View {
        if let err = model.startError {
            Message(title: "yass could not start", detail: err)
        } else if model.servers.isEmpty && model.server == nil {
            if model.section == .about {
                AboutView().padding(.horizontal, 36).padding(.top, 26)
            } else if model.section == .settings {
                SettingsView().padding(.horizontal, 36).padding(.top, 26)
            } else {
                Welcome()
            }
        } else {
            VStack(alignment: .leading, spacing: 0) {
                if let n = model.notice {
                    HStack {
                        Dot(status: "fail")
                        Text(n).font(.system(size: 13)).foregroundStyle(Theme.text)
                        Spacer()
                        Button("Dismiss") { model.notice = nil }.buttonStyle(.plain).foregroundStyle(Theme.text2)
                    }
                    .padding(.horizontal, 36).padding(.vertical, 10)
                    Hairline()
                }
                Group {
                    switch model.section {
                    case .sandboxes:
                        if model.selected != nil { SandboxDetail() } else { SandboxesView() }
                    case .runs: RunsView()
                    case .server: ServerView()
                    case .settings: SettingsView()
                    case .about: AboutView()
                    }
                }
                .padding(.horizontal, 36).padding(.top, 26)
            }
        }
    }
}

struct Message: View {
    let title: String
    let detail: String
    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            Text(title).font(Theme.display(30))
            Text(detail).font(.system(size: 14)).foregroundStyle(Theme.text2).textSelection(.enabled)
        }
        .padding(40)
    }
}

struct TopBar: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        HStack(spacing: 4) {
            Spacer().frame(width: 84)
            ForEach(Section.tabs) { s in
                Button {
                    model.go(s)
                } label: {
                    Text(s.rawValue).font(.system(size: 13, weight: model.section == s ? .medium : .regular))
                        .foregroundStyle(model.section == s ? Theme.text : Theme.text2)
                        .padding(.horizontal, 12).frame(height: 28)
                        .background(Capsule().fill(model.section == s ? Theme.hover : .clear))
                        .contentShape(Capsule())
                }
                .buttonStyle(.plain)
            }
            Spacer()
            Dot(status: model.connected ? "running" : "starting")
            Menu {
                ForEach(model.servers) { s in
                    Button(s.name + "  " + s.user + "@" + s.host) { model.select(server: s.name) }
                }
            } label: {
                Text(status).font(.system(size: 13)).foregroundStyle(Theme.text2)
            }
            .menuStyle(.borderlessButton)
            .fixedSize()
            .padding(.leading, 4)
            icon("gearshape", .settings, "Settings").padding(.leading, 10)
            ZStack(alignment: .topTrailing) {
                icon("info.circle", .about, "About yass")
                if model.update?.kind == "ready" { Circle().fill(Theme.accent).frame(width: 7, height: 7).offset(x: -3, y: 4) }
            }
        }
        .padding(.trailing, 18)
    }

    private func icon(_ symbol: String, _ target: Section, _ help: String) -> some View {
        Button { model.go(target) } label: {
            Image(systemName: symbol).font(.system(size: 14))
                .foregroundStyle(model.section == target ? Theme.text : Theme.text2)
                .frame(width: 30, height: 28)
                .background(Capsule().fill(model.section == target ? Theme.hover : .clear))
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .help(help)
        .accessibilityLabel(help)
    }

    private var status: String {
        if model.servers.isEmpty { return "No server yet" }
        let name = model.server ?? "No server chosen"
        if model.connected { return name }
        return name + (model.connectionError == nil ? ", connecting" : ", not connected")
    }
}

struct Welcome: View {
    @Environment(AppModel.self) private var model
    @State private var adding = false
    var body: some View {
        VStack(spacing: 14) {
            Spacer()
            Mark(size: 72)
            Text("Add your first server").font(Theme.display(30))
            Text("yass sets up any Linux machine you can reach over SSH and runs your agents' sandboxes on it.")
                .font(.system(size: 14)).foregroundStyle(Theme.text2).multilineTextAlignment(.center).frame(maxWidth: 440)
            Button("Add a server") { adding = true }.buttonStyle(PrimaryPill()).padding(.top, 6)
            if let c = model.cli, c.installed, c.onPath {
                Text("yass command installed for \(c.shell)")
                    .font(.system(size: 12)).foregroundStyle(Theme.text3).padding(.top, 10)
            }
            Spacer()
            Spacer()
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .sheet(isPresented: $adding) { AddServerSheet() }
    }
}

struct Mark: View {
    let size: CGFloat
    var body: some View {
        if let url = Bundle.main.resourceURL?.appendingPathComponent("yass-mark.png"), let image = NSImage(contentsOf: url) {
            Image(nsImage: image).resizable().interpolation(.high).frame(width: size, height: size)
                .clipShape(RoundedRectangle(cornerRadius: size * 0.22))
                .overlay(RoundedRectangle(cornerRadius: size * 0.22).strokeBorder(Theme.line, lineWidth: 1))
        }
    }
}
