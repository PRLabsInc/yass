import SwiftUI

struct ServerView: View {
    @Environment(AppModel.self) private var model
    @State private var doomed: Snapshot?
    @State private var removing: Removal?
    @State private var sheet: ServerSheet?

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                PageHeader(title: model.host?.hostname ?? model.server ?? "Server", subtitle: subtitle) {
                    trailing
                }
                HStack {
                    Segments(items: ServerTab.allCases, selected: model.serverTab, title: { $0.rawValue }) { model.show($0) }
                    Spacer()
                }
                .padding(.bottom, 12)
                Hairline()
                switch model.serverTab {
                case .overview: overview
                case .accounts: accounts
                case .secrets: secrets
                case .webhooks: webhooks
                case .activity: activity
                case .log: log
                }
            }
            .padding(.bottom, 28)
        }
        .sheet(item: $sheet) { kind in
            switch kind {
            case .account: AddAccountSheet()
            case .secret: AddSecretSheet()
            case .webhook: AddWebhookSheet()
            }
        }
        .confirmationDialog("Delete snapshot \(doomed?.name ?? "")?", isPresented: Binding(get: { doomed != nil }, set: { if !$0 { doomed = nil } })) {
            Button("Delete", role: .destructive) {
                if let s = doomed { Task { await model.deleteSnapshot(s.id) } }
                doomed = nil
            }
        } message: { Text("New sandboxes can no longer start from it. This cannot be undone.") }
        .confirmationDialog("Remove \(removing?.name ?? "")?", isPresented: Binding(get: { removing != nil }, set: { if !$0 { removing = nil } })) {
            Button("Remove", role: .destructive) {
                if let r = removing {
                    Task {
                        switch r.kind {
                        case .account: await model.removeAccount(r.id)
                        case .secret: await model.removeSecret(r.id)
                        case .webhook: await model.removeWebhook(r.id)
                        }
                    }
                }
                removing = nil
            }
        } message: { Text(removing?.warning ?? "") }
    }

    @ViewBuilder private var trailing: some View {
        switch model.serverTab {
        case .overview: Button("Check again") { Task { model.doctor = nil; await model.loadDoctor() } }.buttonStyle(GhostPill()).disabled(!model.connected)
        case .accounts: Button("Add an account") { sheet = .account }.buttonStyle(PrimaryPill()).disabled(!model.connected)
        case .secrets: Button("Add a secret") { sheet = .secret }.buttonStyle(PrimaryPill()).disabled(!model.connected)
        case .webhooks: Button("Add a webhook") { sheet = .webhook }.buttonStyle(PrimaryPill()).disabled(!model.connected)
        case .activity: EmptyView()
        case .log: Button("Read again") { Task { await model.loadServerTab() } }.buttonStyle(GhostPill()).disabled(!model.connected)
        }
    }

    private func newestFirst(_ text: String) -> String {
        text.split(separator: "\n", omittingEmptySubsequences: true).reversed().joined(separator: "\n")
    }

    private func empty(_ text: String) -> some View {
        Text(text).font(.system(size: 13)).foregroundStyle(Theme.text2).padding(.top, 18)
    }

    private func line<Lead: View>(@ViewBuilder lead: () -> Lead, detail: String, when: String, remove: Removal) -> some View {
        VStack(spacing: 0) {
            HStack(spacing: 12) {
                lead().frame(width: 220, alignment: .leading)
                Text(detail).font(.system(size: 13)).foregroundStyle(Theme.text2).lineLimit(1).truncationMode(.middle)
                Spacer()
                Text(ago(when)).font(.system(size: 12)).foregroundStyle(Theme.text2)
                Button("Remove") { removing = remove }.buttonStyle(GhostPill(tint: Theme.bad)).disabled(model.busy.contains(remove.id))
            }
            .padding(.vertical, 9)
            Hairline()
        }
    }

    @ViewBuilder private var accounts: some View {
        Text("AI accounts your agents use. Each key is kept encrypted on this server and is never shown again.").font(.system(size: 13)).foregroundStyle(Theme.text2).padding(.top, 16).padding(.bottom, 6)
        if model.accounts.isEmpty { empty("No accounts on this server.") }
        ForEach(model.accounts) { a in
            line(lead: { AIBadge(provider: a.provider) }, detail: a.label + (a.enabled ? "" : ", turned off"), when: a.createdAt,
                 remove: Removal(kind: .account, id: a.id, name: AIProvider.name(a.provider) + " " + a.label, warning: "Agents on this server can no longer use it."))
        }
    }

    @ViewBuilder private var secrets: some View {
        Text("Values a sandbox may use without ever seeing them. The sandbox gets a placeholder, and the server swaps in the real value only for the hosts you allow.").font(.system(size: 13)).foregroundStyle(Theme.text2).padding(.top, 16).padding(.bottom, 6)
        if model.secrets.isEmpty { empty("No secrets on this server.") }
        ForEach(model.secrets) { s in
            line(lead: { Text(s.name).font(Theme.mono(13)) }, detail: (s.allowedHosts ?? []).isEmpty ? "No hosts allowed" : "Only for " + (s.allowedHosts ?? []).joined(separator: ", "), when: s.createdAt,
                 remove: Removal(kind: .secret, id: s.id, name: s.name, warning: "Sandboxes that use its placeholder stop working with it."))
        }
    }

    @ViewBuilder private var webhooks: some View {
        Text("Addresses this server calls when something happens to a sandbox.").font(.system(size: 13)).foregroundStyle(Theme.text2).padding(.top, 16).padding(.bottom, 6)
        if model.webhooks.isEmpty { empty("No webhooks on this server.") }
        ForEach(model.webhooks) { w in
            line(lead: { Text(w.events.isEmpty || w.events == "*" ? "Every event" : w.events).font(.system(size: 13, weight: .medium)).lineLimit(1) }, detail: w.url, when: w.createdAt,
                 remove: Removal(kind: .webhook, id: w.id, name: "this webhook", warning: "The server stops calling " + w.url + "."))
        }
    }

    @ViewBuilder private var activity: some View {
        if model.events.isEmpty { empty("Nothing has happened on this server since it last started.") }
        ForEach(model.events) { e in
            HStack(alignment: .firstTextBaseline, spacing: 12) {
                Text(moment(e.timestamp)).font(.system(size: 12)).foregroundStyle(Theme.text2).frame(width: 150, alignment: .leading)
                Text(e.type.replacingOccurrences(of: ".", with: " ").replacingOccurrences(of: "_", with: " ")).font(.system(size: 13, weight: .medium)).frame(width: 170, alignment: .leading)
                Text(e.sandboxId.map { id in model.sandboxes.first { $0.id == id }?.name ?? id } ?? "").font(Theme.mono(12)).frame(width: 150, alignment: .leading).lineLimit(1)
                Text(e.message ?? "").font(.system(size: 13)).foregroundStyle(Theme.text2).lineLimit(2)
                Spacer()
            }
            .padding(.vertical, 8)
            Hairline()
        }
    }

    @ViewBuilder private var log: some View {
        if let e = model.daemonLogError {
            empty(e)
        } else if let l = model.daemonLog {
            Text(l.lines.isEmpty ? "The log is empty." : newestFirst(l.lines)).font(Theme.mono(11.5)).foregroundStyle(Theme.text).textSelection(.enabled)
                .frame(maxWidth: .infinity, alignment: .leading).padding(.top, 14)
        } else {
            empty(model.connected ? "Reading the server log" : (model.connectionError ?? "Not connected"))
        }
    }

    @ViewBuilder private var overview: some View {
        Group {
                if let v = model.serverVersion, !v.server.isEmpty, v.canUpdate {
                    HStack(spacing: 12) {
                        VStack(alignment: .leading, spacing: 3) {
                            Text(v.older ? "This server runs an older yass" : "This server and this app run different yass builds").font(.system(size: 13, weight: .medium))
                            Text(model.busy.contains("server") ? (model.progress.last ?? "Starting") : "It runs \(v.server) and this app carries \(v.app). Installing the app's build restarts the server program. Sandboxes keep running.")
                                .font(.system(size: 13)).foregroundStyle(Theme.text2)
                        }
                        Spacer()
                        Button(model.busy.contains("server") ? "Updating" : (v.older ? "Update server" : "Install this build")) { Task { await model.updateServer() } }
                            .buttonStyle(PrimaryPill()).disabled(model.busy.contains("server"))
                    }
                    .padding(.vertical, 14)
                    Hairline()
                }
                if let h = model.health {
                    HStack(alignment: .top) {
                        Fact(label: "Version", value: h.version)
                        Fact(label: "Isolation", value: h.runtime ?? "")
                        Fact(label: "Up for", value: duration(h.uptimeSeconds))
                        Fact(label: "Sandboxes", value: "\(h.activeSandboxes) running, \(h.totalSandboxes) total")
                    }
                    .padding(.top, 18)
                }
                if let host = model.host {
                    HStack(alignment: .top) {
                        if let n = host.providerName, !n.isEmpty { Fact(label: "Runs on", value: n) }
                        Fact(label: "System", value: host.os + " " + host.arch)
                        Fact(label: "Processors", value: "\(host.cpus)")
                        Fact(label: "Memory free", value: "\(host.memoryAvailableMb) of \(host.memoryTotalMb) MB")
                        Fact(label: "Disk free", value: "\(host.diskFreeGb) GB")
                    }
                    .padding(.top, 16)
                }
                SectionTitle(text: "Health checks")
                if model.doctor == nil {
                    Text(model.connected ? "Checking the server" : (model.connectionError ?? "Not connected")).font(.system(size: 13)).foregroundStyle(Theme.text2)
                }
                ForEach(model.doctor?.checks ?? []) { c in
                    HStack(alignment: .firstTextBaseline, spacing: 10) {
                        Dot(status: c.status)
                        Text(c.name.replacingOccurrences(of: "_", with: " ")).font(.system(size: 13, weight: .medium)).frame(width: 170, alignment: .leading)
                        VStack(alignment: .leading, spacing: 3) {
                            Text(c.detail).font(.system(size: 13)).foregroundStyle(Theme.text2)
                            if let hint = c.hint, !hint.isEmpty { Text(hint).font(.system(size: 12)).foregroundStyle(Theme.accent) }
                        }
                        .textSelection(.enabled)
                        Spacer()
                    }
                    .padding(.vertical, 8)
                    Hairline()
                }
                SectionTitle(text: "Snapshots")
                if model.snapshots.isEmpty {
                    Text("No snapshots on this server.").font(.system(size: 13)).foregroundStyle(Theme.text2)
                }
                ForEach(model.snapshots) { s in
                    HStack {
                        Text(s.name).font(.system(size: 13, weight: .medium)).frame(width: 180, alignment: .leading)
                        Text(s.storageRef).font(Theme.mono(12)).foregroundStyle(Theme.text2)
                        Spacer()
                        Text(ago(s.createdAt)).font(.system(size: 12)).foregroundStyle(Theme.text2)
                        Button("Delete") { doomed = s }.buttonStyle(GhostPill(tint: Theme.bad))
                    }
                    .padding(.vertical, 7)
                    Hairline()
                }
        }
    }

    private var subtitle: String {
        guard let s = model.servers.first(where: { $0.name == model.server }) else { return "" }
        return "\(s.user)@\(s.host), over SSH"
    }
}

enum ServerSheet: String, Identifiable {
    case account, secret, webhook
    var id: String { rawValue }
}

struct Removal {
    enum Kind { case account, secret, webhook }
    let kind: Kind
    let id: String
    let name: String
    let warning: String
}

struct SheetFrame<Content: View>: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    let title: String
    let note: String
    let action: String
    let ready: Bool
    let submit: () async -> Bool
    @ViewBuilder var content: Content

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text(title).font(Theme.display(24))
            Text(note).font(.system(size: 13)).foregroundStyle(Theme.text2).fixedSize(horizontal: false, vertical: true)
            content
            if let e = model.formError { Text(e).font(.system(size: 12)).foregroundStyle(Theme.bad).fixedSize(horizontal: false, vertical: true) }
            HStack {
                Spacer()
                Button("Cancel") { dismiss() }.buttonStyle(GhostPill())
                Button(model.busy.contains("form") ? "Saving" : action) {
                    Task { if await submit() { dismiss() } }
                }
                .buttonStyle(PrimaryPill()).disabled(!ready || model.busy.contains("form"))
            }
        }
        .padding(26).frame(width: 460).background(Theme.bg)
        .onAppear { model.formError = nil }
    }
}

struct AddAccountSheet: View {
    @Environment(AppModel.self) private var model
    @State private var provider = "anthropic"
    @State private var label = ""
    @State private var key = ""

    var body: some View {
        SheetFrame(title: "Add an account", note: "The key is sent to your server over SSH, kept encrypted there, and never shown again.", action: "Add account",
                   ready: !key.isEmpty, submit: { await model.addAccount(provider: provider, label: label.trimmingCharacters(in: .whitespaces), secret: key) }) {
            VStack(alignment: .leading, spacing: 5) {
                Text("Provider").font(.system(size: 12)).foregroundStyle(Theme.text2)
                Menu {
                    ForEach(AIProvider.all) { p in Button(p.name) { provider = p.id } }
                } label: {
                    AIBadge(provider: provider)
                }
                .menuStyle(.borderlessButton).fixedSize()
            }
            Field(label: "Label (optional)", hint: "team key", text: $label)
            Field(label: "API key or token", text: $key, secure: true)
        }
    }
}

struct AddSecretSheet: View {
    @Environment(AppModel.self) private var model
    @State private var name = ""
    @State private var value = ""
    @State private var hosts = ""

    var body: some View {
        SheetFrame(title: "Add a secret", note: "Sandboxes get a placeholder, never the value. The server swaps in the real value only on requests to the hosts you list.", action: "Add secret",
                   ready: !name.trimmingCharacters(in: .whitespaces).isEmpty && !value.isEmpty && !list.isEmpty, submit: { await model.addSecret(name: name.trimmingCharacters(in: .whitespaces), value: value, hosts: list) }) {
            Field(label: "Name", hint: "API_TOKEN", text: $name)
            Field(label: "Value", text: $value, secure: true)
            Field(label: "Allowed hosts, separated by commas", hint: "api.example.com", text: $hosts)
        }
    }

    private var list: [String] {
        hosts.split(separator: ",").map { $0.trimmingCharacters(in: .whitespaces) }.filter { !$0.isEmpty }
    }
}

struct AddWebhookSheet: View {
    @Environment(AppModel.self) private var model
    @State private var url = ""
    @State private var secret = ""
    @State private var events = ""

    var body: some View {
        SheetFrame(title: "Add a webhook", note: "The server sends a request to this address when something happens to a sandbox.", action: "Add webhook",
                   ready: url.hasPrefix("https://") || url.hasPrefix("http://"), submit: { await model.addWebhook(url: url.trimmingCharacters(in: .whitespaces), secret: secret, events: events.trimmingCharacters(in: .whitespaces)) }) {
            Field(label: "Address", hint: "https://example.com/hooks/yass", text: $url)
            Field(label: "Signing secret (optional)", text: $secret, secure: true)
            Field(label: "Events (optional, every event when empty)", hint: "sandbox.created,sandbox.deleted", text: $events)
        }
    }
}
