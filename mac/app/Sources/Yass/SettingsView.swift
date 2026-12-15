import AppKit
import SwiftUI

struct SettingsView: View {
    @Environment(AppModel.self) private var model
    @State private var adding = false
    @State private var doomed: ServerInfo?

    var body: some View {
        Column {
            Text("Settings").font(Theme.display(30))
            Block(title: "Servers") {
                Card {
                    if model.servers.isEmpty {
                        Row(title: "No server yet", last: true) { EmptyView() }
                    }
                    ForEach(Array(model.servers.enumerated()), id: \.element.id) { i, s in
                        Row(title: s.name, note: "\(s.user)@\(s.host), port \(s.port)", extra: s.active ? "Default" : "", last: i == model.servers.count - 1) {
                            HStack(spacing: 8) {
                                if !s.active { Button("Open first") { Task { await model.makeDefault(s.name) } }.buttonStyle(GhostPill()) }
                                Button("Remove") { doomed = s }.buttonStyle(GhostPill(tint: Theme.bad))
                            }
                        }
                    }
                }
                HStack {
                    Button("Add a server") { adding = true }.buttonStyle(PrimaryPill())
                    if let e = model.formError { Text(e).font(.system(size: 12)).foregroundStyle(Theme.bad) }
                }
            }
            Block(title: "Command line") {
                Card {
                    Row(title: "yass command", note: model.cli?.summary ?? "", extra: model.cli?.detail ?? "", last: true) {
                        Switch(on: model.settings.installCli) { Task { await model.setCLI(!model.settings.installCli) } }
                    }
                }
                if let e = model.cli?.error, !e.isEmpty { Text(e).font(.system(size: 12)).foregroundStyle(Theme.bad).fixedSize(horizontal: false, vertical: true).textSelection(.enabled) }
            }
            Block(title: "Appearance") {
                Card {
                    Row(title: "Light or dark", last: true) {
                        Segments(items: ["", "light", "dark"], selected: model.settings.look, title: { $0 == "" ? "Same as this Mac" : ($0 == "light" ? "Light" : "Dark") }) { model.setLook($0) }
                    }
                }
            }
            Block(title: "Updates") {
                Card {
                    Row(title: "Update automatically", last: true) {
                        Switch(on: model.settings.autoUpdate) { model.setAutoUpdate(!model.settings.autoUpdate) }
                    }
                }
                Button("Version and updates") { model.go(.about) }.buttonStyle(GhostPill())
            }
        }
        .sheet(isPresented: $adding) { AddServerSheet() }
        .task { await model.loadCLI(fresh: true) }
        .confirmationDialog("Remove \(doomed?.name ?? "") from this Mac?", isPresented: Binding(get: { doomed != nil }, set: { if !$0 { doomed = nil } })) {
            Button("Remove", role: .destructive) {
                if let s = doomed { Task { await model.removeServer(s.name) } }
                doomed = nil
            }
        } message: { Text("The server itself and its sandboxes keep running. Only this Mac forgets how to reach it.") }
    }
}

struct AddServerSheet: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var target = ""
    @State private var name = ""
    @State private var port = "22"
    @State private var identity = ""

    private var working: Bool { model.busy.contains("server") }

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text("Add a server").font(Theme.display(24))
            Text("Any Linux machine you can reach over SSH with a key. yass installs its server program there and starts it.")
                .font(.system(size: 13)).foregroundStyle(Theme.text2).fixedSize(horizontal: false, vertical: true)
            Field(label: "Address", hint: "ubuntu@203.0.113.10", text: $target)
            HStack(spacing: 10) {
                Field(label: "Name (optional)", hint: "prod", text: $name)
                Field(label: "SSH port", hint: "22", text: $port).frame(width: 90)
            }
            VStack(alignment: .leading, spacing: 5) {
                Text("SSH key").font(.system(size: 12)).foregroundStyle(Theme.text2)
                HStack(spacing: 8) {
                    Text(identity.isEmpty ? "Your default keys and SSH agent" : (identity as NSString).abbreviatingWithTildeInPath)
                        .font(.system(size: 13)).foregroundStyle(identity.isEmpty ? Theme.text2 : Theme.text).lineLimit(1).truncationMode(.middle)
                    Spacer()
                    if !identity.isEmpty { Button("Clear") { identity = "" }.buttonStyle(GhostPill()) }
                    Button("Choose a key") { choose() }.buttonStyle(GhostPill())
                }
            }
            if working {
                VStack(alignment: .leading, spacing: 4) {
                    ForEach(Array(model.progress.suffix(5).enumerated()), id: \.offset) { i, line in
                        Text(line).font(.system(size: 12)).foregroundStyle(i == min(model.progress.count, 5) - 1 ? Theme.text : Theme.text3).lineLimit(1)
                    }
                    if model.progress.isEmpty { Text("Starting").font(.system(size: 12)).foregroundStyle(Theme.text2) }
                }
            }
            if let e = model.formError, !working { Text(e).font(.system(size: 12)).foregroundStyle(Theme.bad).fixedSize(horizontal: false, vertical: true).textSelection(.enabled) }
            HStack {
                Spacer()
                Button("Cancel") { dismiss() }.buttonStyle(GhostPill()).disabled(working)
                Button(working ? "Setting up" : "Add server") {
                    Task {
                        if await model.addServer(target: target.trimmingCharacters(in: .whitespaces), name: name.trimmingCharacters(in: .whitespaces), port: Int(port) ?? 22, identity: identity) {
                            model.go(.sandboxes)
                            dismiss()
                        }
                    }
                }
                .buttonStyle(PrimaryPill()).disabled(working || target.trimmingCharacters(in: .whitespaces).isEmpty)
            }
        }
        .padding(26).frame(width: 460).background(Theme.bg)
        .onAppear { model.formError = nil }
    }

    private func choose() {
        let panel = NSOpenPanel()
        panel.canChooseFiles = true
        panel.canChooseDirectories = false
        panel.allowsMultipleSelection = false
        panel.showsHiddenFiles = true
        panel.directoryURL = FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent(".ssh")
        panel.prompt = "Use this key"
        if panel.runModal() == .OK, let url = panel.url { identity = url.path }
    }
}
